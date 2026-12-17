// avatar-api je backend Face Avatar Studia. Jedna binárka, tři režimy
// (AVATAR_MODE):
//
//   - api    — produkční API na JODĚ: fronta, data, žádné GPU
//   - worker — bere joby z API, GPU si půjčuje přes spark-broker
//   - local  — výchozí, vývoj: API i worker v jednom procesu, ComfyUI
//     přímo na AVATAR_COMFY_URL (např. přes `make tunnel`)
//
// `avatar-api healthcheck` je healthcheck pro Docker (distroless nemá curl).
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/ol1n/avatar/api/internal/attrs"
	"github.com/ol1n/avatar/api/internal/comfy"
	"github.com/ol1n/avatar/api/internal/config"
	"github.com/ol1n/avatar/api/internal/handler"
	"github.com/ol1n/avatar/api/internal/pose"
	"github.com/ol1n/avatar/api/internal/preset"
	"github.com/ol1n/avatar/api/internal/store"
	"github.com/ol1n/avatar/api/internal/train"
	"github.com/ol1n/avatar/api/internal/worker"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))

	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}

	if err := run(); err != nil {
		slog.Error("avatar-api skončilo chybou", "err", err)
		os.Exit(1)
	}
}

func run() error {
	mode, err := config.ParseMode(os.Getenv("AVATAR_MODE"))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if mode == config.ModeWorker {
		return runWorker(ctx)
	}
	return runAPI(ctx, mode)
}

func runAPI(ctx context.Context, mode config.Mode) error {
	cfg, err := config.Load(mode)
	if err != nil {
		return err
	}

	presets, err := preset.NewStore(cfg.PresetsDir(), cfg.LicensesPath())
	if err != nil {
		return err
	}
	table, err := attrs.Load(cfg.AttributesPath())
	if err != nil {
		return err
	}
	slog.Info("atributová tabulka načtena", "version", table.Version, "attributes", len(table.Attributes))

	poses, err := pose.Load(cfg.PosesPath())
	if err != nil {
		return err
	}
	// Křížová kontrola hned při startu: preset s neznámou pózou nebo
	// volba atributu bez kostry by jinak spadly až při prvním renderu.
	if err := comfy.ValidatePoses(presets.List(false), table, poses); err != nil {
		return err
	}
	slog.Info("knihovna póz načtena", "poses", len(poses.Poses))

	st, err := store.Open(ctx, cfg.DBPath, time.Now)
	if err != nil {
		return err
	}
	defer st.Close() //nolint:errcheck

	deps := handler.Deps{Cfg: cfg, Presets: presets, Table: table, Poses: poses, Store: st, Now: time.Now}

	var comfyClient *comfy.Client
	if mode == config.ModeLocal {
		comfyClient = comfy.NewClient(cfg.ComfyURL, cfg.ComfyTimeout)
		deps.Comfy = comfyClient
		// Vestavěný worker mluví s API přes HTTP jako ten skutečný.
		// Token si proces vymyslí sám, když ho nikdo nenastavil.
		if cfg.WorkerToken == "" {
			cfg.WorkerToken = randomToken()
		}
	}

	api := handler.New(deps)

	r := chi.NewRouter()
	r.Use(chimw.RequestID)
	r.Use(chimw.RealIP)
	r.Use(chimw.Recoverer)
	r.Use(requestLogger)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: cfg.CORSOrigins,
		AllowedMethods: []string{"GET", "POST", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type", "Authorization"},
		MaxAge:         300,
	}))
	api.Routes(r)

	// Hot-reload presetů a licenčního registru bez restartu (§8.1).
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go presets.WatchDir(5*time.Second, stopWatch)

	go api.RunSweeper(ctx)

	srv := &http.Server{
		Addr:    cfg.ListenAddr,
		Handler: r,
		// Bez WriteTimeout schválně: SSE stream u /renders/{id}/events
		// běží desítky sekund a fixní timeout by ho utnul uprostřed.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("naslouchání na %s: %w", cfg.ListenAddr, err)
	}

	go func() {
		slog.Info("avatar-api naslouchá",
			"mode", mode,
			"addr", cfg.ListenAddr,
			"data", cfg.DataDir,
			"storage", cfg.StorageDir,
			"db", cfg.DBPath,
		)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server spadl", "err", err)
		}
	}()

	if mode == config.ModeLocal {
		self := "http://" + loopback(ln.Addr().String())
		w, err := buildWorker(self, cfg.WorkerToken, "local", comfyClient, true)
		if err != nil {
			return err
		}
		go func() {
			if err := w.Run(ctx); err != nil {
				slog.Error("vestavěný worker skončil", "err", err)
			}
		}()
		slog.Info("vestavěný worker běží", "comfy", cfg.ComfyURL)
	}

	<-ctx.Done()
	slog.Info("ukončuji, dobíhají otevřená spojení")
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutCancel()
	return srv.Shutdown(shutCtx)
}

func runWorker(ctx context.Context) error {
	apiURL := os.Getenv("AVATAR_API_URL")
	token := os.Getenv("WORKER_TOKEN")
	if apiURL == "" || token == "" {
		return errors.New("režim worker potřebuje AVATAR_API_URL a WORKER_TOKEN")
	}
	name := os.Getenv("AVATAR_WORKER_NAME")
	if name == "" {
		h, _ := os.Hostname()
		name = "worker-" + h
	}
	port := config.EnvInt("AVATAR_TUNNEL_LOCAL_PORT", 18188)
	comfyClient := comfy.NewClient(fmt.Sprintf("http://127.0.0.1:%d", port),
		time.Duration(config.EnvInt("AVATAR_COMFY_TIMEOUT_SECONDS", 300))*time.Second)

	w, err := buildWorker(apiURL, token, name, comfyClient, false)
	if err != nil {
		return err
	}
	slog.Info("worker běží", "api", apiURL, "name", name, "comfy_port", port)
	return w.Run(ctx)
}

// buildWorker složí worker z konfigurace v env. local=true je vestavěný
// worker režimu local: bez brokeru a bez vlastního tunelu.
func buildWorker(apiURL, token, name string, comfyClient *comfy.Client, local bool) (*worker.Worker, error) {
	sparkHost := config.EnvStr("AVATAR_SPARK_HOST", "spark")

	// Trénink běží na stroji s GPU, worker na něj sahá přes SSH.
	// V režimu local platí AVATAR_TRAIN_SSH_HOST jako dřív (prázdné = lokálně).
	trainCfg := train.DefaultConfig()
	trainCfg.SSHHost = os.Getenv("AVATAR_TRAIN_SSH_HOST")
	if !local && trainCfg.SSHHost == "" {
		trainCfg.SSHHost = sparkHost
	}
	trainCfg.Steps = config.EnvInt("AVATAR_TRAIN_STEPS", trainCfg.Steps)
	trainCfg.Rank = config.EnvInt("AVATAR_TRAIN_RANK", trainCfg.Rank)
	trainCfg.Resolution = config.EnvInt("AVATAR_TRAIN_RESOLUTION", trainCfg.Resolution)

	workDir := config.EnvStr("AVATAR_WORKER_DIR", filepath.Join(os.TempDir(), "avatar-worker"))
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return nil, fmt.Errorf("pracovní adresář workeru: %w", err)
	}

	wcfg := worker.Config{
		Poll:           time.Duration(config.EnvInt("AVATAR_WORKER_POLL_SECONDS", 10)) * time.Second,
		IdleRelease:    time.Duration(config.EnvInt("AVATAR_WORKER_IDLE_SECONDS", 120)) * time.Second,
		LeaseHeartbeat: 3 * time.Minute,
		LeaseMax:       time.Duration(config.EnvInt("AVATAR_LEASE_MINUTES", 60)-5) * time.Minute,
		JobHeartbeat:   30 * time.Second,
		ComfyTimeout:   time.Duration(config.EnvInt("AVATAR_COMFY_TIMEOUT_SECONDS", 300)) * time.Second,
		ComfyWait:      60 * time.Second,
		// Kořen ComfyUI na GPU stroji: o dvě úrovně výš než models/loras.
		ComfyRoot: config.EnvStr("AVATAR_SPARK_COMFY_DIR", filepath.Dir(filepath.Dir(trainCfg.LoRADir))),
		WorkDir:   workDir,
		Train:     trainCfg,
	}

	deps := worker.Deps{
		API:     worker.NewClient(apiURL, token, name),
		Comfy:   comfyClient,
		Trainer: train.NewScriptRunner(trainCfg),
		Remote:  worker.LocalFS{},
	}
	if trainCfg.SSHHost != "" {
		deps.Remote = &worker.SSHFS{Host: trainCfg.SSHHost, Cmd: worker.ExecCommander{}}
	}

	// Vision model pro čtení rysů ze selfie (vLLM, služba vl brokeru).
	// Režim local ho čeká na AVATAR_VL_URL (make tunnel), worker přes
	// vlastní tunel. AVATAR_VL_URL=off analýzu vypne.
	vlModel := config.EnvStr("AVATAR_VL_MODEL", "vl")
	vlLocalPort := config.EnvInt("AVATAR_VL_TUNNEL_LOCAL_PORT", 18041)
	vlURL := fmt.Sprintf("http://127.0.0.1:%d", vlLocalPort)
	if local {
		vlURL = config.EnvStr("AVATAR_VL_URL", vlURL)
	}
	if vlURL != "off" {
		deps.VL = worker.NewVLClient(vlURL, vlModel, 2*time.Minute)
	}
	if local {
		deps.Broker = worker.NoBroker{}
		deps.Tunnel = worker.NoTunnel{}
		wcfg.Poll = 2 * time.Second
		wcfg.LeaseMax = 24 * time.Hour
	} else {
		deps.Broker = &worker.Sparkctl{
			Bin:     config.EnvStr("AVATAR_SPARKCTL", "sparkctl"),
			Project: "avatar",
			// Služby oddělené čárkou; vl je add-on profilu comfy.
			Services: config.EnvStr("AVATAR_LEASE_SERVICES", "comfyui,vl"),
			Minutes:  config.EnvInt("AVATAR_LEASE_MINUTES", 60),
			Priority: config.EnvInt("AVATAR_LEASE_PRIORITY", 20),
			Title:    "avatar: worker (render, trénink LoRA, rysy)",
			Cmd:      worker.ExecCommander{},
		}
		comfyTunnel := &worker.SSHTunnel{
			Host:       sparkHost,
			LocalPort:  config.EnvInt("AVATAR_TUNNEL_LOCAL_PORT", 18188),
			RemotePort: config.EnvInt("AVATAR_TUNNEL_REMOTE_PORT", 8188),
			Spawn:      worker.ExecSpawn,
			CheckPort:  worker.LocalPortFree,
		}
		deps.Tunnel = comfyTunnel
		if deps.VL != nil {
			deps.Tunnel = worker.Tunnels{comfyTunnel, &worker.SSHTunnel{
				Host:       sparkHost,
				LocalPort:  vlLocalPort,
				RemotePort: config.EnvInt("AVATAR_VL_TUNNEL_REMOTE_PORT", 8041),
				Spawn:      worker.ExecSpawn,
				CheckPort:  worker.LocalPortFree,
			}}
		}
	}
	return worker.New(wcfg, deps), nil
}

// loopback převede adresu posluchače na adresu, na kterou se dá připojit.
func loopback(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "::" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

func randomToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// healthcheck se ptá vlastního /health. Pro Docker HEALTHCHECK.
func healthcheck() int {
	addr := config.EnvStr("AVATAR_LISTEN_ADDR", ":8092")
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		port = strconv.Itoa(8092)
	}
	c := &http.Client{Timeout: 4 * time.Second}
	resp, err := c.Get("http://127.0.0.1:" + port + "/health")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "health:", resp.Status)
		return 1
	}
	return 0
}

// requestLogger loguje requesty; SSE stream vynechává, aby log nezaplavil.
func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)

		if strings.HasSuffix(r.URL.Path, "/events") {
			return
		}
		slog.Info("http",
			"method", r.Method,
			"path", r.URL.Path,
			"status", ww.Status(),
			"bytes", ww.BytesWritten(),
			"ms", time.Since(start).Milliseconds(),
			"req_id", chimw.GetReqID(r.Context()),
		)
	})
}
