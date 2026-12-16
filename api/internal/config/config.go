package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Mode určuje, co binárka dělá.
type Mode string

const (
	// ModeLocal je vývoj na jednom stroji: API a worker v jednom procesu,
	// ComfyUI přímo na AVATAR_COMFY_URL (typicky přes `make tunnel`).
	ModeLocal Mode = "local"
	// ModeAPI je produkční API (JODA): fronta, data, žádné GPU.
	ModeAPI Mode = "api"
	// ModeWorker bere joby z API a počítá je na GPU stroji přes lease brokeru.
	ModeWorker Mode = "worker"
)

// ParseMode přečte AVATAR_MODE. Prázdné = local, aby `make run` fungoval jako dřív.
func ParseMode(s string) (Mode, error) {
	switch Mode(s) {
	case "", ModeLocal:
		return ModeLocal, nil
	case ModeAPI, ModeWorker:
		return Mode(s), nil
	}
	return "", fmt.Errorf("neznámý AVATAR_MODE %q (api|worker|local)", s)
}

// Config je konfigurace API (režimy api a local). Všechno přes env,
// žádný config soubor — stejný pattern jako gen-queue v AiStacku.
type Config struct {
	Mode       Mode
	ListenAddr string

	// DataDir obsahuje presets/, attributes.yaml a licenses.yaml.
	DataDir string
	// StorageDir drží nahrané fotky a vyrenderované výsledky.
	StorageDir string
	// DBPath je SQLite databáze. Výchozí je uvnitř StorageDir.
	DBPath string

	// ComfyURL a ComfyTimeout používá jen režim local (vestavěný worker).
	ComfyURL     string
	ComfyTimeout time.Duration

	// MaxUploadBytes je strop na jednu fotku.
	MaxUploadBytes int64
	// MaxPhotos je strop na počet fotek jedné identity (§3.3: doporuč 3–5).
	MaxPhotos int

	// PublicBaseURL se používá pro sestavení URL na výsledky.
	PublicBaseURL string

	CORSOrigins []string

	// WorkerToken chrání /worker/v1. V režimu api je povinný.
	WorkerToken string
	// AdminToken chrání /admin/v1. Prázdný = admin endpointy vypnuté.
	AdminToken string

	// JobLease je doba, po které se job bez heartbeatu vrátí do fronty.
	JobLease time.Duration
	// MaxAttempts je strop pokusů na jeden job.
	MaxAttempts int

	// Limity na zařízení.
	MaxFacesPerDevice int
	RendersPerDay     int
	TrainingsPerDay   int
	DeviceRegsPerHour int
	RenderRetention   time.Duration
	PhotoRetention    time.Duration
	SweepInterval     time.Duration
	MaxResultBytes    int64
}

func Load(mode Mode) (*Config, error) {
	c := &Config{
		Mode:              mode,
		ListenAddr:        envStr("AVATAR_LISTEN_ADDR", ":8092"),
		DataDir:           envStr("AVATAR_DATA_DIR", "../data"),
		StorageDir:        envStr("AVATAR_STORAGE_DIR", "./storage"),
		DBPath:            os.Getenv("AVATAR_DB_PATH"),
		ComfyURL:          envStr("AVATAR_COMFY_URL", "http://127.0.0.1:8188"),
		ComfyTimeout:      time.Duration(envInt("AVATAR_COMFY_TIMEOUT_SECONDS", 300)) * time.Second,
		MaxUploadBytes:    int64(envInt("AVATAR_MAX_UPLOAD_MB", 12)) * 1024 * 1024,
		MaxPhotos:         envInt("AVATAR_MAX_PHOTOS", 5),
		PublicBaseURL:     envStr("AVATAR_PUBLIC_BASE_URL", "http://127.0.0.1:8092"),
		CORSOrigins:       []string{envStr("AVATAR_CORS_ORIGIN", "*")},
		WorkerToken:       os.Getenv("WORKER_TOKEN"),
		AdminToken:        os.Getenv("ADMIN_TOKEN"),
		JobLease:          time.Duration(envInt("AVATAR_JOB_LEASE_SECONDS", 300)) * time.Second,
		MaxAttempts:       envInt("AVATAR_JOB_MAX_ATTEMPTS", 3),
		MaxFacesPerDevice: envInt("AVATAR_MAX_FACES_PER_DEVICE", 3),
		RendersPerDay:     envInt("AVATAR_RENDERS_PER_DAY", 60),
		TrainingsPerDay:   envInt("AVATAR_TRAININGS_PER_DAY", 2),
		DeviceRegsPerHour: envInt("AVATAR_DEVICE_REGS_PER_HOUR", 10),
		RenderRetention:   time.Duration(envInt("AVATAR_RENDER_RETENTION_DAYS", 30)) * 24 * time.Hour,
		PhotoRetention:    time.Duration(envInt("AVATAR_PHOTO_RETENTION_DAYS", 7)) * 24 * time.Hour,
		SweepInterval:     time.Duration(envInt("AVATAR_SWEEP_SECONDS", 60)) * time.Second,
		MaxResultBytes:    int64(envInt("AVATAR_MAX_RESULT_MB", 32)) * 1024 * 1024,
	}

	if c.Mode == ModeAPI && c.WorkerToken == "" {
		return nil, fmt.Errorf("režim api potřebuje WORKER_TOKEN")
	}

	abs, err := filepath.Abs(c.DataDir)
	if err != nil {
		return nil, err
	}
	c.DataDir = abs

	abs, err = filepath.Abs(c.StorageDir)
	if err != nil {
		return nil, err
	}
	c.StorageDir = abs
	if c.DBPath == "" {
		c.DBPath = filepath.Join(c.StorageDir, "avatar.db")
	}

	for _, d := range []string{c.FacesDir(), c.RendersDir(), filepath.Dir(c.DBPath)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("adresář %s: %w", d, err)
		}
	}

	// Chybějící datové soubory jsou chyba konfigurace, ne runtime —
	// ať to spadne při startu s jasnou hláškou, ne až u prvního requestu.
	for _, p := range []string{c.PresetsDir(), c.AttributesPath(), c.LicensesPath()} {
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("chybí datový soubor %s (nastav AVATAR_DATA_DIR): %w", p, err)
		}
	}

	return c, nil
}

func (c *Config) PresetsDir() string     { return filepath.Join(c.DataDir, "presets") }
func (c *Config) AttributesPath() string { return filepath.Join(c.DataDir, "attributes.yaml") }
func (c *Config) LicensesPath() string   { return filepath.Join(c.DataDir, "licenses.yaml") }
func (c *Config) PosesPath() string      { return filepath.Join(c.DataDir, "poses.yaml") }
func (c *Config) FacesDir() string       { return filepath.Join(c.StorageDir, "faces") }
func (c *Config) RendersDir() string     { return filepath.Join(c.StorageDir, "renders") }

func envStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// EnvStr a EnvInt jsou exportované pro konfiguraci workeru.
func EnvStr(key, def string) string  { return envStr(key, def) }
func EnvInt(key string, def int) int { return envInt(key, def) }
