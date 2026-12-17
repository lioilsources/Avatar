// Package worker bere joby z fronty API a počítá je na GPU stroji.
//
// Prázdná fronta = žádný lease. Když je práce, worker si přes broker
// půjčí ComfyUI a vision model (`sparkctl lease avatar comfyui,vl …`),
// otevře ssh tunely,
// odpracuje frontu a po dvou minutách nečinnosti lease vrátí s metrikami.
// Úklid po smazaných identitách (job delete) GPU nepotřebuje a jede
// i bez lease.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ol1n/avatar/api/internal/comfy"
	"github.com/ol1n/avatar/api/internal/queue"
	"github.com/ol1n/avatar/api/internal/train"
)

// Comfy je podmnožina comfy.Client, kterou worker potřebuje.
type Comfy interface {
	Health(ctx context.Context) error
	UploadImage(ctx context.Context, name string, data []byte) (string, error)
	Queue(ctx context.Context, g comfy.Graph) (string, error)
	Watch(ctx context.Context, promptID string, samplerNodes []string, progress chan<- comfy.Progress) ([]comfy.ImageRef, error)
	FetchImage(ctx context.Context, ref comfy.ImageRef) ([]byte, error)
}

// API je podmnožina Client — rozhraní kvůli testům.
type API interface {
	Queue(ctx context.Context) (queue.Stats, error)
	Claim(ctx context.Context, types ...string) (*queue.Claim, error)
	Download(ctx context.Context, path string) ([]byte, error)
	Heartbeat(ctx context.Context, id string) error
	Progress(ctx context.Context, id string, p queue.Progress) error
	ResultPNG(ctx context.Context, id string, png []byte) error
	ResultJSON(ctx context.Context, id string, v any) error
	Fail(ctx context.Context, id, msg string, retry bool) error
	Release(ctx context.Context, id string) error
}

// Config řídí chování workeru.
type Config struct {
	// Poll je interval dotazu na frontu, když není práce.
	Poll time.Duration
	// IdleRelease je doba nečinnosti, po které se lease vrátí brokeru.
	IdleRelease time.Duration
	// LeaseHeartbeat je interval `sparkctl hb`.
	LeaseHeartbeat time.Duration
	// LeaseMax je délka lease; před jejím koncem se lease vrátí a vezme nový.
	LeaseMax time.Duration
	// JobHeartbeat je interval heartbeatu jobu do API.
	JobHeartbeat time.Duration
	// ComfyTimeout je strop na jeden render.
	ComfyTimeout time.Duration
	// ComfyWait je, jak dlouho čekat na ComfyUI po otevření tunelu.
	ComfyWait time.Duration
	// ComfyRoot je adresář ComfyUI na GPU stroji (input/, output/).
	ComfyRoot string
	// WorkDir je lokální adresář na fotky pro trénink. Po tréninku se maže.
	WorkDir string
	// Train je konfigurace tréninku (cesty na GPU stroji, hyperparametry).
	Train train.Config
}

// Deps jsou vnější závislosti workeru.
type Deps struct {
	API     API
	Comfy   Comfy
	Broker  Broker
	Tunnel  Tunnel
	Trainer train.Runner
	Remote  RemoteFS
	// VL je vision model pro čtení rysů ze selfie. nil = worker joby
	// analyze nebere (zůstanou ve frontě pro worker, který VL má).
	VL  VL
	Now func() time.Time
	// Sleep čeká d nebo do zrušení ctx. Testy ho nahrazují no-opem.
	Sleep func(ctx context.Context, d time.Duration) error
}

type Worker struct {
	cfg Config
	Deps
	lease *lease
}

type lease struct {
	id       string
	started  time.Time
	lastWork time.Time
	ok       int
	failed   int
	loras    int
	traits   int
	tunnel   Closer

	// ctx se zruší, když broker přestane přijímat heartbeat (lease odsunutá).
	ctx    context.Context
	cancel context.CancelFunc
	stopHB chan struct{}
	hbDone sync.WaitGroup
}

func New(cfg Config, d Deps) *Worker {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sleep == nil {
		d.Sleep = sleepCtx
	}
	return &Worker{cfg: cfg, Deps: d}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Run pracuje, dokud neskončí ctx. Na konci vrátí lease.
func (w *Worker) Run(ctx context.Context) error {
	defer w.finishLease(context.WithoutCancel(ctx), "konec workeru")
	for {
		worked, err := w.Step(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			slog.Error("worker: krok selhal", "err", err)
		}
		if !worked {
			if w.Sleep(ctx, w.cfg.Poll) != nil {
				return nil
			}
		}
	}
}

// Step udělá jeden krok smyčky. Vrací true, když zpracoval job.
func (w *Worker) Step(ctx context.Context) (bool, error) {
	st, err := w.API.Queue(ctx)
	if err != nil {
		return false, fmt.Errorf("stav fronty: %w", err)
	}

	// Úklid nepotřebuje GPU, jen ssh — jede i bez lease.
	if st.Queued[queue.TypeDelete] > 0 {
		c, err := w.API.Claim(ctx, queue.TypeDelete)
		if err != nil {
			return false, err
		}
		if c != nil {
			w.runJob(ctx, ctx, c)
			return true, nil
		}
	}

	gpu := st.Queued[queue.TypeRender] + st.Queued[queue.TypeTrain]
	types := []string{queue.TypeRender, queue.TypeTrain, queue.TypeDelete}
	if w.VL != nil {
		gpu += st.Queued[queue.TypeAnalyze]
		types = append(types, queue.TypeAnalyze)
	}
	if w.lease != nil {
		switch {
		case w.lease.ctx.Err() != nil:
			w.finishLease(ctx, "broker lease odsunul")
		case w.Now().Sub(w.lease.started) >= w.cfg.LeaseMax:
			// Lease má pevnou délku; vrátí se a příští krok si vezme nový.
			w.finishLease(ctx, "vypršela délka lease")
		case gpu == 0 && w.Now().Sub(w.lease.lastWork) >= w.cfg.IdleRelease:
			w.finishLease(ctx, "fronta prázdná")
		}
	}
	if gpu == 0 {
		return false, nil
	}

	if w.lease == nil {
		if err := w.startLease(ctx); err != nil {
			return false, err
		}
	}

	c, err := w.API.Claim(ctx, types...)
	if err != nil {
		return false, err
	}
	if c == nil {
		return false, nil
	}
	w.runJob(ctx, w.lease.ctx, c)
	if w.lease != nil {
		w.lease.lastWork = w.Now()
	}
	return true, nil
}

// startLease půjčí GPU, spustí heartbeat a zpřístupní ComfyUI.
func (w *Worker) startLease(ctx context.Context) error {
	slog.Info("worker: fronta má práci, žádám o lease")
	id, err := w.Broker.Lease(ctx)
	if err != nil {
		return err
	}
	lctx, cancel := context.WithCancel(ctx)
	l := &lease{id: id, started: w.Now(), lastWork: w.Now(), ctx: lctx, cancel: cancel, stopHB: make(chan struct{})}
	w.lease = l

	l.hbDone.Add(1)
	go func() {
		defer l.hbDone.Done()
		t := time.NewTicker(w.cfg.LeaseHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-l.stopHB:
				return
			case <-lctx.Done():
				return
			case <-t.C:
				if err := w.Broker.Heartbeat(lctx, id); err != nil {
					slog.Error("worker: heartbeat lease selhal, končím s lease", "lease", id, "err", err)
					cancel()
					return
				}
			}
		}
	}()

	if err := w.ensureComfy(lctx); err != nil {
		w.failLease(ctx, err)
		return err
	}
	slog.Info("worker: lease běží", "lease", id)
	return nil
}

// ensureComfy otevře vlastní tunel na GPU stroj a počká na ComfyUI.
// Bez tunelu (režim local) stačí, že ComfyUI odpovídá. S tunelem se na
// to, co už na lokálním portu odpovídá, nespoléhá: 17. 12. tam na M2
// visel cizí tunel na jiný stroj a worker na něj nahrál selfie.
func (w *Worker) ensureComfy(ctx context.Context) error {
	if _, direct := w.Tunnel.(NoTunnel); direct && w.Comfy.Health(ctx) == nil {
		return nil
	}
	t, err := w.Tunnel.Open()
	if err != nil {
		return err
	}
	w.lease.tunnel = t
	deadline := w.Now().Add(w.cfg.ComfyWait)
	for {
		err := w.Comfy.Health(ctx)
		if err == nil {
			return nil
		}
		if !w.Now().Before(deadline) {
			return fmt.Errorf("ComfyUI po otevření tunelu neodpovídá: %w", err)
		}
		if err := w.Sleep(ctx, 2*time.Second); err != nil {
			return err
		}
	}
}

func (w *Worker) closeLease() *lease {
	l := w.lease
	if l == nil {
		return nil
	}
	w.lease = nil
	close(l.stopHB)
	l.cancel()
	l.hbDone.Wait()
	if l.tunnel != nil {
		if err := l.tunnel.Close(); err != nil {
			slog.Warn("worker: zavření tunelu", "err", err)
		}
	}
	return l
}

// finishLease vrátí lease brokeru s metrikami.
func (w *Worker) finishLease(ctx context.Context, why string) {
	l := w.closeLease()
	if l == nil {
		return
	}
	metrics := map[string]any{"images": map[string]int{"ok": l.ok, "failed": l.failed}}
	if l.loras > 0 {
		metrics["loras"] = l.loras
	}
	if l.traits > 0 {
		metrics["traits"] = l.traits
	}
	if err := w.Broker.Done(ctx, l.id, metrics); err != nil {
		slog.Error("worker: sparkctl done selhal", "lease", l.id, "err", err)
		return
	}
	slog.Info("worker: lease vrácen", "lease", l.id, "why", why, "ok", l.ok, "failed", l.failed, "loras", l.loras, "traits", l.traits)
}

// failLease ohlásí brokeru fatální chybu (tunel, ComfyUI nedostupné).
func (w *Worker) failLease(ctx context.Context, cause error) {
	l := w.closeLease()
	if l == nil {
		return
	}
	if err := w.Broker.Fail(ctx, l.id, cause.Error()); err != nil {
		slog.Error("worker: sparkctl fail selhal", "lease", l.id, "err", err)
	}
	slog.Error("worker: lease ukončen chybou", "lease", l.id, "err", cause)
}

// runJob zpracuje job. apiCtx je kontext pro hlášení do API, jobCtx
// navíc končí se ztrátou lease.
func (w *Worker) runJob(apiCtx, leaseCtx context.Context, c *queue.Claim) {
	log := slog.With("job", c.ID, "type", c.Type, "attempt", c.Attempts)
	jobCtx, cancel := context.WithCancel(leaseCtx)
	defer cancel()

	// Heartbeat jobu do API. 409 = job nám už nepatří, práce se zahodí.
	hbStop := make(chan struct{})
	var hbWG sync.WaitGroup
	hbWG.Add(1)
	go func() {
		defer hbWG.Done()
		t := time.NewTicker(w.cfg.JobHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-hbStop:
				return
			case <-jobCtx.Done():
				return
			case <-t.C:
				if err := w.API.Heartbeat(apiCtx, c.ID); errors.Is(err, ErrJobGone) {
					log.Warn("job už workeru nepatří, přerušuji", "err", err)
					cancel()
					return
				}
			}
		}
	}()
	defer func() { close(hbStop); hbWG.Wait() }()

	var err error
	switch {
	case c.Render != nil:
		err = w.render(jobCtx, apiCtx, c)
	case c.Train != nil:
		err = w.train(jobCtx, apiCtx, c)
	case c.Delete != nil:
		err = w.cleanup(jobCtx, apiCtx, c)
	case c.Analyze != nil && w.VL != nil:
		err = w.analyze(jobCtx, apiCtx, c)
	default:
		err = fmt.Errorf("job %s nemá zadání", c.ID)
	}

	switch {
	case err == nil:
		log.Info("job hotov")
		if w.lease != nil {
			switch c.Type {
			case queue.TypeRender:
				w.lease.ok++
			case queue.TypeTrain:
				w.lease.loras++
			case queue.TypeAnalyze:
				w.lease.traits++
			}
		}
	case errors.Is(err, ErrJobGone):
		log.Warn("job zrušen na straně API", "err", err)
	case leaseCtx.Err() != nil && apiCtx.Err() == nil:
		// Lease odsunutá uprostřed práce: job se vrátí do fronty bez
		// započtení pokusu a dokončí se s příštím lease.
		log.Warn("lease skončila uprostřed jobu, vracím ho do fronty", "err", err)
		if rerr := w.API.Release(apiCtx, c.ID); rerr != nil {
			log.Error("vrácení jobu selhalo", "err", rerr)
		}
	default:
		log.Error("job selhal", "err", err)
		if c.Type == queue.TypeRender && w.lease != nil {
			w.lease.failed++
		}
		if ferr := w.API.Fail(apiCtx, c.ID, err.Error(), true); ferr != nil {
			log.Error("hlášení selhání do API selhalo", "err", ferr)
		}
		// Spadlé ComfyUI uprostřed lease je fatální: lease se ukončí
		// a příští krok si vezme nový (a nový tunel).
		if c.Type == queue.TypeRender && w.lease != nil && w.Comfy.Health(apiCtx) != nil {
			w.failLease(apiCtx, fmt.Errorf("ComfyUI přestalo odpovídat: %w", err))
		}
	}
}

// stageNames překládá stavy ComfyUI pro uživatele.
var stageNames = map[string]string{
	"queued":  "ve frontě ComfyUI",
	"running": "renderuju",
	"done":    "ukládám",
}

func (w *Worker) render(ctx, apiCtx context.Context, c *queue.Claim) error {
	spec := c.Render
	ctx, cancel := context.WithTimeout(ctx, w.cfg.ComfyTimeout)
	defer cancel()

	if err := w.API.Progress(apiCtx, c.ID, queue.Progress{Stage: "příprava"}); err != nil {
		return err
	}
	for _, in := range spec.Inputs {
		data, err := w.API.Download(ctx, in.Path)
		if err != nil {
			return fmt.Errorf("vstup %s: %w", in.Name, err)
		}
		got, err := w.Comfy.UploadImage(ctx, in.Name, data)
		if err != nil {
			return fmt.Errorf("upload %s do ComfyUI: %w", in.Name, err)
		}
		// Graf odkazuje na pevné jméno; jiné jméno by render tiše rozbilo.
		if got != in.Name {
			return fmt.Errorf("ComfyUI uložilo %s jako %s", in.Name, got)
		}
	}

	promptID, err := w.Comfy.Queue(ctx, spec.Graph)
	if err != nil {
		return err
	}

	progress := make(chan comfy.Progress, 32)
	fwd := make(chan struct{})
	go func() {
		defer close(fwd)
		var lastPct float64
		var lastStage string
		for p := range progress {
			stage := stageNames[p.Stage]
			if stage == "" {
				stage = lastStage
			}
			if p.Percent-lastPct < 3 && stage == lastStage && p.Percent < 100 {
				continue
			}
			lastPct, lastStage = max(lastPct, p.Percent), stage
			if err := w.API.Progress(apiCtx, c.ID, queue.Progress{Percent: p.Percent, Stage: stage}); errors.Is(err, ErrJobGone) {
				cancel()
			}
		}
	}()
	images, err := w.Comfy.Watch(ctx, promptID, spec.SamplerNodes, progress)
	<-fwd
	if err != nil {
		return err
	}
	if len(images) == 0 {
		return fmt.Errorf("ComfyUI nevrátilo žádný obrázek")
	}

	data, err := w.Comfy.FetchImage(ctx, images[0])
	if err != nil {
		return err
	}
	if err := w.API.ResultPNG(apiCtx, c.ID, data); err != nil {
		return err
	}

	// Výstup na GPU stroji je kopie výsledku s tváří uživatele — po
	// předání do API tam nemá co dělat.
	if isUUID(spec.RecipeID) {
		out := filepath.Join(w.cfg.ComfyRoot, "output", "avatar", spec.RecipeID+"_*")
		if err := w.Remote.Remove(apiCtx, out); err != nil {
			slog.Warn("worker: smazání výstupu ComfyUI selhalo", "job", c.ID, "err", err)
		}
	}
	return nil
}

func (w *Worker) train(ctx, apiCtx context.Context, c *queue.Claim) error {
	if !isUUID(c.FaceID) {
		return fmt.Errorf("neplatné face_id %q", c.FaceID)
	}
	ctx, cancel := context.WithTimeout(ctx, w.cfg.Train.Timeout)
	defer cancel()

	dir := filepath.Join(w.cfg.WorkDir, c.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("pracovní adresář: %w", err)
	}
	// Fotky na workeru i na GPU stroji jsou jen pracovní kopie —
	// po tréninku (i neúspěšném) se mažou.
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			slog.Warn("worker: úklid fotek selhal", "dir", dir, "err", err)
		}
		remote := filepath.Join(w.cfg.Train.RemoteWorkDir, c.FaceID)
		if err := w.Remote.Remove(apiCtx, remote); err != nil {
			slog.Warn("worker: úklid fotek na GPU stroji selhal", "dir", remote, "err", err)
		}
	}()

	var images []string
	for _, in := range c.Train.Photos {
		data, err := w.API.Download(ctx, in.Path)
		if err != nil {
			return fmt.Errorf("fotka %s: %w", in.Name, err)
		}
		p := filepath.Join(dir, filepath.Base(in.Name))
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return fmt.Errorf("zápis fotky: %w", err)
		}
		images = append(images, p)
	}
	if len(images) == 0 {
		return fmt.Errorf("trénink bez fotek")
	}

	if err := w.API.Progress(apiCtx, c.ID, queue.Progress{Stage: "trénink"}); err != nil {
		return err
	}
	var lastPct float64 = -1
	res, err := w.Trainer.Run(ctx, train.Request{
		JobID:   c.ID,
		FaceID:  c.FaceID,
		Images:  images,
		Trigger: c.Train.Trigger,
	}, func(p train.Job) {
		if p.Percent-lastPct < 1 {
			return
		}
		lastPct = p.Percent
		err := w.API.Progress(apiCtx, c.ID, queue.Progress{Percent: p.Percent, Stage: "trénink", Step: p.Step, Steps: p.Steps})
		if errors.Is(err, ErrJobGone) {
			cancel()
		}
	})
	if err != nil {
		return err
	}
	if err := w.API.ResultJSON(apiCtx, c.ID, queue.TrainResult{
		LoRAName: res.LoRAName, Trigger: res.Trigger, SizeMB: res.SizeMB,
	}); err != nil {
		// LoRA vznikla, ale API ji nepřijalo (identita mezitím smazaná
		// a job zrušený) — nesmí zůstat na GPU stroji bez vlastníka.
		if errors.Is(err, ErrJobGone) {
			if derr := w.Trainer.DeleteLoRA(apiCtx, res.LoRAName); derr != nil {
				slog.Error("worker: LORA BEZ VLASTNÍKA NEJDE SMAZAT", "lora", res.LoRAName, "err", derr)
			}
		}
		return err
	}
	return nil
}

// vlTimeout je strop na jednu odpověď vision modelu.
const vlTimeout = 2 * time.Minute

// analyze přečte rysy ze selfie. Surovou odpověď modelu předá API,
// které ji vyfiltruje na povolené volby. Fotka se na GPU stroj neukládá,
// jde jen v těle requestu.
func (w *Worker) analyze(ctx, apiCtx context.Context, c *queue.Claim) error {
	ctx, cancel := context.WithTimeout(ctx, vlTimeout)
	defer cancel()
	if err := w.API.Progress(apiCtx, c.ID, queue.Progress{Stage: "čtu rysy"}); err != nil {
		return err
	}
	photo, err := w.API.Download(ctx, c.Analyze.Photo.Path)
	if err != nil {
		return fmt.Errorf("selfie: %w", err)
	}
	content, err := w.VL.Describe(ctx, c.Analyze.Prompt, photo)
	if err != nil {
		return err
	}
	return w.API.ResultJSON(apiCtx, c.ID, queue.AnalyzeResult{Content: content})
}

// loraNameRe je tvar jména user LoRA (podadresář/<face_id>.safetensors).
var loraNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9_-]+\.safetensors$`)

// cleanup smaže na GPU stroji všechno, co po identitě zůstalo:
// LoRA, pracovní fotky a referenční fotku v input/ ComfyUI.
func (w *Worker) cleanup(ctx, apiCtx context.Context, c *queue.Claim) error {
	if !isUUID(c.FaceID) {
		return fmt.Errorf("neplatné face_id %q", c.FaceID)
	}
	if lora := c.Delete.LoRAName; lora != "" {
		if !loraNameRe.MatchString(lora) {
			return fmt.Errorf("nečekané jméno LoRA %q", lora)
		}
		if err := w.Trainer.DeleteLoRA(ctx, lora); err != nil {
			return fmt.Errorf("mazání LoRA: %w", err)
		}
	}
	paths := []string{
		filepath.Join(w.cfg.Train.RemoteWorkDir, c.FaceID),
		filepath.Join(w.cfg.ComfyRoot, "input", "avatar_ref_"+c.FaceID+".*"),
	}
	if err := w.Remote.Remove(ctx, paths...); err != nil {
		return err
	}
	return w.API.ResultJSON(apiCtx, c.ID, struct{}{})
}

func isUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil && len(s) == 36
}
