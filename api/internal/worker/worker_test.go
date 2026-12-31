package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ol1n/avatar/api/internal/attrs"
	"github.com/ol1n/avatar/api/internal/comfy"
	"github.com/ol1n/avatar/api/internal/config"
	"github.com/ol1n/avatar/api/internal/handler"
	"github.com/ol1n/avatar/api/internal/pose"
	"github.com/ol1n/avatar/api/internal/preset"
	"github.com/ol1n/avatar/api/internal/store"
	"github.com/ol1n/avatar/api/internal/train"
)

// Testy skládají skutečné API (SQLite v temp adresáři, handler přes
// httptest) se skutečným workerem; falešné jsou jen broker, tunel,
// ComfyUI, trenér a vzdálené mazání. Žádná síť mimo loopback, žádné
// time.Now — hodiny posouvá test.

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fakeBroker struct {
	mu     sync.Mutex
	leases int
	done   []any
	failed []string
	hbErr  error
}

func (b *fakeBroker) Lease(context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.leases++
	return fmt.Sprintf("lease-%d", b.leases), nil
}
func (b *fakeBroker) Heartbeat(context.Context, string) error { return b.hbErr }
func (b *fakeBroker) Done(_ context.Context, _ string, m any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.done = append(b.done, m)
	return nil
}
func (b *fakeBroker) Fail(_ context.Context, _ string, msg string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failed = append(b.failed, msg)
	return nil
}

type fakeTunnel struct {
	opened, closed int
	comfy          *fakeComfy
}

func (t *fakeTunnel) Open() (Closer, error) {
	t.opened++
	t.comfy.up = true // tunel zpřístupní ComfyUI
	return closerFunc(func() error { t.closed++; t.comfy.up = false; return nil }), nil
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

type fakeComfy struct {
	up       bool
	uploads  []string
	graphs   int
	watchErr error
}

func (c *fakeComfy) Health(context.Context) error {
	if !c.up {
		return errors.New("connection refused")
	}
	return nil
}
func (c *fakeComfy) UploadImage(_ context.Context, name string, _ []byte) (string, error) {
	c.uploads = append(c.uploads, name)
	return name, nil
}
func (c *fakeComfy) Queue(context.Context, comfy.Graph) (string, error) {
	c.graphs++
	return "prompt-1", nil
}
func (c *fakeComfy) Watch(_ context.Context, _ string, _ []string, ch chan<- comfy.Progress) ([]comfy.ImageRef, error) {
	defer close(ch)
	if c.watchErr != nil {
		return nil, c.watchErr
	}
	ch <- comfy.Progress{Stage: "running", Percent: 50}
	ch <- comfy.Progress{Stage: "done", Percent: 100}
	return []comfy.ImageRef{{Filename: "x.png"}}, nil
}
func (c *fakeComfy) FetchImage(context.Context, comfy.ImageRef) ([]byte, error) {
	return append([]byte("\x89PNG\r\n\x1a\n"), []byte("data")...), nil
}

type fakeTrainer struct {
	images  []string
	deleted []string
}

func (t *fakeTrainer) Run(_ context.Context, req train.Request, onProgress func(train.Job)) (*train.Result, error) {
	t.images = req.Images
	for _, p := range req.Images {
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("fotka pro trénink chybí: %w", err)
		}
	}
	onProgress(train.Job{Percent: 50, Step: 500, Steps: 1000})
	return &train.Result{LoRAName: "avatar/" + req.FaceID + ".safetensors", Trigger: req.Trigger, SizeMB: 22}, nil
}

func (t *fakeTrainer) DeleteLoRA(_ context.Context, name string) error {
	t.deleted = append(t.deleted, name)
	return nil
}

type fakeRemote struct{ removed []string }

func (r *fakeRemote) Remove(_ context.Context, paths ...string) error {
	r.removed = append(r.removed, paths...)
	return nil
}

type env struct {
	t       *testing.T
	clock   *clock
	srv     *httptest.Server
	api     *handler.API
	cfg     *config.Config
	w       *Worker
	broker  *fakeBroker
	tunnel  *fakeTunnel
	comfy   *fakeComfy
	trainer *fakeTrainer
	remote  *fakeRemote
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	data := filepath.Join("..", "..", "..", "data")
	dir := t.TempDir()
	cfg := &config.Config{
		Mode:              config.ModeAPI,
		DataDir:           data,
		StorageDir:        dir,
		MaxUploadBytes:    1 << 20,
		MaxPhotos:         5,
		PublicBaseURL:     "http://test",
		WorkerToken:       "worker-secret",
		JobLease:          5 * time.Minute,
		MaxAttempts:       3,
		MaxFacesPerDevice: 2,
		RendersPerDay:     3,
		TrainingsPerDay:   1,
		DeviceRegsPerHour: 100,
		RenderRetention:   30 * 24 * time.Hour,
		PhotoRetention:    7 * 24 * time.Hour,
		MaxResultBytes:    1 << 20,
	}
	for _, d := range []string{cfg.FacesDir(), cfg.RendersDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	presets, err := preset.NewStore(cfg.PresetsDir(), cfg.LicensesPath())
	if err != nil {
		t.Fatal(err)
	}
	table, err := attrs.Load(cfg.AttributesPath())
	if err != nil {
		t.Fatal(err)
	}
	poses, err := pose.Load(cfg.PosesPath())
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)}
	st, err := store.Open(ctx, filepath.Join(dir, "avatar.db"), c.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	api := handler.New(handler.Deps{Cfg: cfg, Presets: presets, Table: table, Poses: poses, Store: st, Now: c.now})
	r := chi.NewRouter()
	api.Routes(r)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	e := &env{t: t, clock: c, srv: srv, api: api, cfg: cfg,
		broker: &fakeBroker{}, comfy: &fakeComfy{}, trainer: &fakeTrainer{}, remote: &fakeRemote{}}
	e.tunnel = &fakeTunnel{comfy: e.comfy}
	trainCfg := train.DefaultConfig()
	trainCfg.Timeout = time.Minute
	e.w = New(Config{
		Poll:           time.Second,
		IdleRelease:    2 * time.Minute,
		LeaseHeartbeat: time.Hour,
		LeaseMax:       55 * time.Minute,
		JobHeartbeat:   time.Hour,
		ComfyTimeout:   time.Minute,
		ComfyWait:      time.Minute,
		ComfyRoot:      "/gpu/ComfyUI",
		WorkDir:        t.TempDir(),
		Train:          trainCfg,
	}, Deps{
		API:     NewClient(srv.URL, "worker-secret", "w1"),
		Comfy:   e.comfy,
		Broker:  e.broker,
		Tunnel:  e.tunnel,
		Trainer: e.trainer,
		Remote:  e.remote,
		Now:     c.now,
		Sleep:   func(context.Context, time.Duration) error { return nil },
	})
	return e
}

// do pošle request jako zařízení s tokenem.
func (e *env) do(method, path, token string, body io.Reader, ctype string) *http.Response {
	e.t.Helper()
	req, err := http.NewRequest(method, e.srv.URL+path, body)
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func (e *env) json(method, path, token string, in any, wantCode int) map[string]any {
	e.t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	resp := e.do(method, path, token, body, "application/json")
	if resp.StatusCode != wantCode {
		b, _ := io.ReadAll(resp.Body)
		e.t.Fatalf("%s %s: status %d, čekán %d: %s", method, path, resp.StatusCode, wantCode, b)
	}
	out := map[string]any{}
	if resp.StatusCode != http.StatusNoContent {
		_ = json.NewDecoder(resp.Body).Decode(&out)
	}
	return out
}

func (e *env) device() string {
	out := e.json(http.MethodPost, "/v1/devices", "", nil, http.StatusCreated)
	return out["device_token"].(string)
}

func (e *env) consent(token string) {
	e.json(http.MethodPost, "/v1/consents", token, map[string]any{"version": "2026-12", "adult": true, "own_face": true}, http.StatusCreated)
}

func (e *env) upload(token string, wantCode int) map[string]any {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for i := range 2 {
		fw, _ := mw.CreateFormFile("photos", fmt.Sprintf("selfie%d.jpg", i))
		fw.Write([]byte("jpeg-bytes")) //nolint:errcheck
	}
	mw.Close() //nolint:errcheck
	resp := e.do(http.MethodPost, "/v1/faces", token, &buf, mw.FormDataContentType())
	if resp.StatusCode != wantCode {
		b, _ := io.ReadAll(resp.Body)
		e.t.Fatalf("upload: status %d, čekán %d: %s", resp.StatusCode, wantCode, b)
	}
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out
}

func (e *env) step() bool {
	e.t.Helper()
	worked, err := e.w.Step(context.Background())
	if err != nil {
		e.t.Fatalf("step: %v", err)
	}
	return worked
}

func TestAccessControl(t *testing.T) {
	e := newEnv(t)

	// Katalog je veřejný, zbytek chce token.
	if r := e.do(http.MethodGet, "/v1/presets", "", nil, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("katalog bez tokenu: %d", r.StatusCode)
	}
	if r := e.do(http.MethodGet, "/v1/faces/x", "", nil, ""); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bez tokenu: %d", r.StatusCode)
	}
	if r := e.do(http.MethodGet, "/v1/faces/x", "spatny", nil, ""); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("špatný token: %d", r.StatusCode)
	}
	if r := e.do(http.MethodGet, "/worker/v1/queue", "spatny", nil, ""); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("worker bez tokenu: %d", r.StatusCode)
	}

	a, b := e.device(), e.device()

	// Upload bez souhlasu se odmítne.
	e.upload(a, http.StatusForbidden)
	e.json(http.MethodPost, "/v1/consents", a, map[string]any{"version": "1", "adult": true}, http.StatusBadRequest)
	e.consent(a)
	faceID := e.upload(a, http.StatusCreated)["face_id"].(string)

	// Cizí zařízení identitu nevidí ani nesmaže.
	e.json(http.MethodGet, "/v1/faces/"+faceID, b, nil, http.StatusNotFound)
	e.json(http.MethodDelete, "/v1/faces/"+faceID, b, nil, http.StatusNotFound)
	e.json(http.MethodPost, "/v1/renders", b, map[string]any{"face_id": faceID, "preset_id": "studio-headshot"}, http.StatusNotFound)

	job := e.json(http.MethodPost, "/v1/renders", a, map[string]any{"face_id": faceID, "preset_id": "studio-headshot"}, http.StatusAccepted)
	jobID := job["job_id"].(string)
	if job["stage"] != "čeká na GPU" {
		t.Errorf("nový render nehlásí čekání na GPU: %v", job["stage"])
	}
	e.json(http.MethodGet, "/v1/renders/"+jobID, b, nil, http.StatusNotFound)
	e.json(http.MethodGet, "/v1/recipes/"+job["recipe_id"].(string), b, nil, http.StatusNotFound)

	// Limity: identity a rendery za den.
	e.upload(a, http.StatusCreated)
	e.upload(a, http.StatusTooManyRequests)
	for range 2 {
		e.json(http.MethodPost, "/v1/renders", a, map[string]any{"preset_id": "studio-headshot"}, http.StatusAccepted)
	}
	e.json(http.MethodPost, "/v1/renders", a, map[string]any{"preset_id": "studio-headshot"}, http.StatusTooManyRequests)
	e.clock.advance(25 * time.Hour)
	e.json(http.MethodPost, "/v1/renders", a, map[string]any{"preset_id": "studio-headshot"}, http.StatusAccepted)
}

func TestRenderThroughWorker(t *testing.T) {
	e := newEnv(t)
	tok := e.device()
	e.consent(tok)
	faceID := e.upload(tok, http.StatusCreated)["face_id"].(string)

	// Prázdná fronta: žádný lease.
	if e.step() {
		t.Fatal("worker pracoval nad prázdnou frontou")
	}
	if e.broker.leases != 0 {
		t.Fatal("lease bez práce")
	}

	job := e.json(http.MethodPost, "/v1/renders", tok, map[string]any{"face_id": faceID, "preset_id": "fullbody-studio", "attrs": map[string]any{"gender": "man"}}, http.StatusAccepted)
	jobID := job["job_id"].(string)

	if !e.step() {
		t.Fatal("worker render nezpracoval")
	}
	if e.broker.leases != 1 || e.tunnel.opened != 1 {
		t.Fatalf("lease %d, tunel %d", e.broker.leases, e.tunnel.opened)
	}
	wantRef := "avatar_ref_" + faceID + ".jpg"
	if len(e.comfy.uploads) != 2 || e.comfy.uploads[0] != wantRef || !strings.HasPrefix(e.comfy.uploads[1], "avatar_pose_standing_") {
		t.Fatalf("vstupy do ComfyUI = %v", e.comfy.uploads)
	}

	st := e.json(http.MethodGet, "/v1/renders/"+jobID, tok, nil, http.StatusOK)
	if st["status"] != "done" || st["result_url"] == nil {
		t.Fatalf("stav po renderu = %v", st)
	}
	resp := e.do(http.MethodGet, "/v1/renders/"+jobID+"/result", tok, nil, "")
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || !bytes.HasPrefix(b, []byte("\x89PNG")) {
		t.Fatalf("výsledek: %d", resp.StatusCode)
	}
	rec := e.json(http.MethodGet, "/v1/recipes/"+job["recipe_id"].(string), tok, nil, http.StatusOK)
	if hashes := rec["recipe"].(map[string]any)["model_hashes"]; hashes == nil {
		t.Error("recept po renderu nemá hashe modelů")
	}
	if len(e.remote.removed) != 1 || !strings.Contains(e.remote.removed[0], "/output/avatar/"+job["recipe_id"].(string)) {
		t.Errorf("výstup na GPU stroji nebyl smazán: %v", e.remote.removed)
	}

	// Lease drží, dokud fronta není dvě minuty prázdná.
	e.step()
	if len(e.broker.done) != 0 {
		t.Fatal("lease vrácen hned po jobu")
	}
	e.clock.advance(2 * time.Minute)
	e.step()
	if len(e.broker.done) != 1 || e.tunnel.closed != 1 {
		t.Fatalf("lease po nečinnosti: done %d, tunel zavřen %d", len(e.broker.done), e.tunnel.closed)
	}
	m, _ := json.Marshal(e.broker.done[0])
	if string(m) != `{"images":{"failed":0,"ok":1}}` {
		t.Errorf("metriky = %s", m)
	}

	// Retence výsledku po 30 dnech.
	e.clock.advance(31 * 24 * time.Hour)
	e.api.Sweep(context.Background())
	if r := e.do(http.MethodGet, "/v1/renders/"+jobID+"/result", tok, nil, ""); r.StatusCode != http.StatusGone {
		t.Fatalf("výsledek po retenci: %d", r.StatusCode)
	}
}

func TestRenderFailureIsRetriedThenReported(t *testing.T) {
	e := newEnv(t)
	e.comfy.up = true // něco na portu odpovídá; worker si stejně otevře vlastní tunel
	e.comfy.watchErr = errors.New("render selhal v uzlu KSampler: OOM")
	tok := e.device()
	job := e.json(http.MethodPost, "/v1/renders", tok, map[string]any{"preset_id": "studio-headshot"}, http.StatusAccepted)

	for range 3 {
		e.step()
	}
	st := e.json(http.MethodGet, "/v1/renders/"+job["job_id"].(string), tok, nil, http.StatusOK)
	if st["status"] != "error" || !strings.Contains(fmt.Sprint(st["error"]), "OOM") {
		t.Fatalf("stav po vyčerpání pokusů = %v", st)
	}
	if e.tunnel.opened != 1 {
		t.Errorf("tunel otevřen %d×; worker se nesmí spolehnout na cizí ComfyUI na lokálním portu", e.tunnel.opened)
	}
}

func TestTrainingUpgradesFaceAndPrunesPhotos(t *testing.T) {
	e := newEnv(t)
	tok := e.device()
	e.consent(tok)
	faceID := e.upload(tok, http.StatusCreated)["face_id"].(string)

	e.json(http.MethodPost, "/v1/faces/"+faceID+"/train", tok, nil, http.StatusAccepted)
	e.json(http.MethodPost, "/v1/faces/"+faceID+"/train", tok, nil, http.StatusConflict)
	st := e.json(http.MethodGet, "/v1/faces/"+faceID+"/train", tok, nil, http.StatusOK)
	if st["train_state"] != "queued" {
		t.Fatalf("stav před tréninkem = %v", st)
	}

	if !e.step() {
		t.Fatal("worker trénink nezpracoval")
	}
	if len(e.trainer.images) != 2 {
		t.Fatalf("trenér dostal %d fotek", len(e.trainer.images))
	}
	if _, err := os.Stat(e.trainer.images[0]); !os.IsNotExist(err) {
		t.Error("pracovní kopie fotek na workeru zůstaly")
	}

	f := e.json(http.MethodGet, "/v1/faces/"+faceID, tok, nil, http.StatusOK)
	if f["version"] != float64(2) || f["train_state"] != "done" || f["photos"] != float64(1) || f["photos_pruned"] != true {
		t.Fatalf("identita po tréninku = %v", f)
	}
	dir := filepath.Join(e.cfg.FacesDir(), faceID)
	files, _ := os.ReadDir(dir)
	if len(files) != 1 || files[0].Name() != "00.jpg" {
		t.Fatalf("na disku po retenci zůstalo %v", files)
	}
	// Bez zdrojových fotek se znovu trénovat nedá.
	e.clock.advance(25 * time.Hour)
	e.json(http.MethodPost, "/v1/faces/"+faceID+"/train", tok, nil, http.StatusConflict)

	// Render po tréninku pořád má referenční fotku.
	e.json(http.MethodPost, "/v1/renders", tok, map[string]any{"face_id": faceID, "preset_id": "studio-headshot"}, http.StatusAccepted)
	e.step()
	if e.comfy.uploads[0] != "avatar_ref_"+faceID+".jpg" {
		t.Fatalf("render po retenci nemá referenční fotku: %v", e.comfy.uploads)
	}
}

func TestDeleteFaceCleansUpEverywhere(t *testing.T) {
	e := newEnv(t)
	tok := e.device()
	e.consent(tok)
	faceID := e.upload(tok, http.StatusCreated)["face_id"].(string)
	e.json(http.MethodPost, "/v1/faces/"+faceID+"/train", tok, nil, http.StatusAccepted)
	e.step() // trénink → LoRA
	job := e.json(http.MethodPost, "/v1/renders", tok, map[string]any{"face_id": faceID, "preset_id": "studio-headshot"}, http.StatusAccepted)
	e.step()
	e.clock.advance(3 * time.Minute)
	e.step() // vrátí lease
	leases := e.broker.leases

	e.json(http.MethodDelete, "/v1/faces/"+faceID, tok, nil, http.StatusNoContent)
	if _, err := os.Stat(filepath.Join(e.cfg.FacesDir(), faceID)); !os.IsNotExist(err) {
		t.Error("fotky identity na API zůstaly")
	}
	if r := e.do(http.MethodGet, "/v1/renders/"+job["job_id"].(string)+"/result", tok, nil, ""); r.StatusCode != http.StatusGone {
		t.Errorf("výsledek smazané identity: %d", r.StatusCode)
	}
	e.json(http.MethodGet, "/v1/faces/"+faceID, tok, nil, http.StatusNotFound)

	// Úklid na GPU stroji jede bez lease.
	e.remote.removed = nil
	if !e.step() {
		t.Fatal("worker úklid nezpracoval")
	}
	if e.broker.leases != leases {
		t.Error("úklid si bral lease")
	}
	if len(e.trainer.deleted) != 1 || e.trainer.deleted[0] != "avatar/"+faceID+".safetensors" {
		t.Errorf("smazané LoRA = %v", e.trainer.deleted)
	}
	joined := strings.Join(e.remote.removed, " ")
	if !strings.Contains(joined, "input/avatar_ref_"+faceID+".*") || !strings.Contains(joined, faceID) {
		t.Errorf("vzdálený úklid = %v", e.remote.removed)
	}
	st, err := e.w.API.Queue(context.Background())
	if err != nil || st.Queued["delete"] != 0 {
		t.Fatalf("fronta po úklidu = %+v, %v", st, err)
	}
}

func TestLeaseLostReleasesJob(t *testing.T) {
	e := newEnv(t)
	e.comfy.up = true
	tok := e.device()
	e.json(http.MethodPost, "/v1/renders", tok, map[string]any{"preset_id": "studio-headshot"}, http.StatusAccepted)

	// Broker lease odsunul dřív, než worker job vzal.
	e.broker.hbErr = errors.New("lease preempted")
	if err := e.w.startLease(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.w.lease.cancel()
	e.step()
	if e.broker.leases != 2 {
		t.Fatalf("worker si nevzal nový lease (leases=%d)", e.broker.leases)
	}
}

func TestSparkctlCommands(t *testing.T) {
	var calls [][]string
	cmd := commanderFunc(func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if args[0] == "lease" {
			return []byte("čekám na comfyui…\n  j-42 \n"), nil
		}
		return nil, nil
	})
	s := &Sparkctl{Bin: "sparkctl", Project: "avatar", Services: "comfyui", Minutes: 60, Priority: 20, Title: "avatar: worker", Cmd: cmd}
	ctx := context.Background()
	id, err := s.Lease(ctx)
	if err != nil || id != "j-42" {
		t.Fatalf("lease = %q, %v", id, err)
	}
	_ = s.Heartbeat(ctx, id)
	_ = s.Done(ctx, id, map[string]any{"images": map[string]int{"ok": 3, "failed": 1}})
	_ = s.Fail(ctx, id, "tunel spadl")

	want := []string{
		"sparkctl lease avatar comfyui 60 20 avatar: worker",
		"sparkctl hb j-42",
		`sparkctl done j-42 {"images":{"failed":1,"ok":3}}`,
		"sparkctl fail j-42 tunel spadl",
	}
	for i, w := range want {
		if got := strings.Join(calls[i], " "); got != w {
			t.Errorf("volání %d = %q, čekáno %q", i, got, w)
		}
	}
}

func TestSSHTunnelAndRemoteArgs(t *testing.T) {
	var spawned []string
	tun := &SSHTunnel{Host: "spark", LocalPort: 18188, RemotePort: 8188, Spawn: func(name string, args ...string) (Closer, error) {
		spawned = append([]string{name}, args...)
		return closerFunc(func() error { return nil }), nil
	}}
	if _, err := tun.Open(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(spawned, " "); !strings.Contains(got, "-L 127.0.0.1:18188:127.0.0.1:8188 spark") || !strings.HasPrefix(got, "ssh -N") {
		t.Errorf("ssh tunel = %q", got)
	}

	var ran []string
	fs := &SSHFS{Host: "spark", Cmd: commanderFunc(func(_ context.Context, name string, args ...string) ([]byte, error) {
		ran = append([]string{name}, args...)
		return nil, nil
	})}
	if err := fs.Remove(context.Background(), "/a/b", "/c/d.*"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ran, " "); got != "ssh -o BatchMode=yes spark rm -rf -- /a/b /c/d.*" {
		t.Errorf("vzdálené mazání = %q", got)
	}
}

type commanderFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

func (f commanderFunc) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	return f(ctx, name, args...)
}

func TestSSEStreamsUntilDone(t *testing.T) {
	e := newEnv(t)
	e.comfy.up = true
	tok := e.device()
	job := e.json(http.MethodPost, "/v1/renders", tok, map[string]any{"preset_id": "studio-headshot"}, http.StatusAccepted)

	resp := e.do(http.MethodGet, "/v1/renders/"+job["job_id"].(string)+"/events", tok, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE: %d", resp.StatusCode)
	}
	got := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(resp.Body) // stream končí po event: end
		got <- string(b)
	}()
	e.step()
	select {
	case body := <-got:
		if !strings.Contains(body, `"stage":"čeká na GPU"`) || !strings.Contains(body, `"status":"done"`) || !strings.HasSuffix(body, "event: end\ndata: {}\n\n") {
			t.Fatalf("SSE stream = %s", body)
		}
	case <-time.After(5 * time.Second): // ochrana proti zaseknutí, ne časování
		t.Fatal("SSE stream neskončil")
	}
}

// Obsazený lokální port (cizí tunel na jiný stroj) tunel odmítne
// a ssh se vůbec nespustí.
func TestSSHTunnelRefusesBusyPort(t *testing.T) {
	spawned := false
	tun := &SSHTunnel{Host: "spark", LocalPort: 18188, RemotePort: 8188,
		Spawn: func(string, ...string) (Closer, error) {
			spawned = true
			return closerFunc(func() error { return nil }), nil
		},
		CheckPort: func(int) error { return errors.New("address already in use") },
	}
	if _, err := tun.Open(); err == nil || !strings.Contains(err.Error(), "obsazený") {
		t.Fatalf("Open s obsazeným portem: %v", err)
	}
	if spawned {
		t.Error("ssh spuštěno přes obsazený port")
	}
}

func TestFaceListThumbAndLimit(t *testing.T) {
	e := newEnv(t)
	a, b := e.device(), e.device()
	e.consent(a)

	if got := e.json(http.MethodGet, "/v1/faces", a, nil, http.StatusOK); len(got["faces"].([]any)) != 0 || got["limit"] != float64(2) {
		t.Fatalf("prázdný seznam: %v", got)
	}
	first := e.upload(a, http.StatusCreated)["face_id"].(string)
	e.clock.advance(time.Minute)
	second := e.upload(a, http.StatusCreated)["face_id"].(string)

	// Plno: odpověď nese kód, podle kterého appka nabídne mazání.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("photos", "selfie.jpg")
	fw.Write([]byte("jpeg-bytes")) //nolint:errcheck
	mw.Close()                     //nolint:errcheck
	full := e.do(http.MethodPost, "/v1/faces", a, &buf, mw.FormDataContentType())
	var limitErr map[string]any
	_ = json.NewDecoder(full.Body).Decode(&limitErr)
	if full.StatusCode != http.StatusTooManyRequests || limitErr["code"] != "face_limit" ||
		!strings.Contains(limitErr["error"].(string), "Moje identity") {
		t.Fatalf("limit identit: %d %v", full.StatusCode, limitErr)
	}

	list := e.json(http.MethodGet, "/v1/faces", a, nil, http.StatusOK)["faces"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["face_id"] != second || list[1].(map[string]any)["face_id"] != first {
		t.Fatalf("seznam není od nejnovější: %v", list)
	}
	if got := e.json(http.MethodGet, "/v1/faces", b, nil, http.StatusOK)["faces"].([]any); len(got) != 0 {
		t.Fatalf("cizí zařízení vidí identity: %v", got)
	}

	// Náhled jen pro vlastní zařízení.
	thumb := e.do(http.MethodGet, "/v1/faces/"+first+"/thumb", a, nil, "")
	body, _ := io.ReadAll(thumb.Body)
	if thumb.StatusCode != http.StatusOK || string(body) != "jpeg-bytes" {
		t.Fatalf("náhled: %d %q", thumb.StatusCode, body)
	}
	if r := e.do(http.MethodGet, "/v1/faces/"+first+"/thumb", b, nil, ""); r.StatusCode != http.StatusNotFound {
		t.Fatalf("cizí náhled: %d", r.StatusCode)
	}

	// Smazání jedné identity uvolní místo.
	e.json(http.MethodDelete, "/v1/faces/"+first, a, nil, http.StatusNoContent)
	if got := e.json(http.MethodGet, "/v1/faces", a, nil, http.StatusOK)["faces"].([]any); len(got) != 1 {
		t.Fatalf("po smazání: %v", got)
	}
	if r := e.do(http.MethodGet, "/v1/faces/"+first+"/thumb", a, nil, ""); r.StatusCode != http.StatusNotFound {
		t.Fatalf("náhled smazané identity: %d", r.StatusCode)
	}
	e.upload(a, http.StatusCreated)
}
