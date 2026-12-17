package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeVL je OpenAI-kompatibilní server jako vLLM na GPU stroji.
type fakeVL struct {
	mu       sync.Mutex
	requests []map[string]any
	reply    string
	status   int
}

func (f *fakeVL) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.requests = append(f.requests, req)
		status, reply := f.status, f.reply
		f.mu.Unlock()
		if status != 0 {
			http.Error(w, "model nenačten", status)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": reply}}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (e *env) withVL(f *fakeVL) {
	e.w.VL = NewVLClient(f.server(e.t).URL, "vl", time.Minute)
}

func TestAnalyzeFillsFaceTraits(t *testing.T) {
	e := newEnv(t)
	vl := &fakeVL{reply: "```json\n{\"gender\": \"man\", \"age\": \"forties\", \"beard\": \"full_beard\", " +
		"\"glasses\": \"glasses\", \"hair_color\": \"auburn\", \"hair_style\": \"short\", \"ethnicity\": \"nordic\"}\n```"}
	e.withVL(vl)
	tok := e.device()
	e.consent(tok)
	faceID := e.upload(tok, 201)["face_id"].(string)

	f := e.json(http.MethodGet, "/v1/faces/"+faceID, tok, nil, http.StatusOK)
	if f["traits"] != nil {
		t.Fatalf("rysy před analýzou = %v", f["traits"])
	}

	if !e.step() {
		t.Fatal("worker analýzu nezpracoval")
	}
	if e.broker.leases != 1 {
		t.Fatalf("analýza bez lease (leases=%d)", e.broker.leases)
	}

	// Tvar requestu na vLLM.
	if len(vl.requests) != 1 {
		t.Fatalf("requestů na VL: %d", len(vl.requests))
	}
	req := vl.requests[0]
	if req["model"] != "vl" || req["temperature"] != float64(0) {
		t.Errorf("model/teplota = %v/%v", req["model"], req["temperature"])
	}
	parts := req["messages"].([]any)[0].(map[string]any)["content"].([]any)
	img := parts[0].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	text := parts[1].(map[string]any)["text"].(string)
	if !strings.HasPrefix(img, "data:") || !strings.Contains(img, ";base64,") {
		t.Errorf("fotka není data URL: %.40s", img)
	}
	if !strings.Contains(text, `"full_beard"`) || strings.Contains(text, `"original"`) {
		t.Errorf("prompt = %s", text)
	}

	f = e.json(http.MethodGet, "/v1/faces/"+faceID, tok, nil, http.StatusOK)
	want := map[string]any{"gender": "man", "age": "forties", "beard": "full_beard", "glasses": "glasses", "hair_color": "auburn", "hair_style": "short"}
	if !reflect.DeepEqual(f["traits"], want) {
		t.Fatalf("rysy = %v", f["traits"])
	}

	// Stylizovaný preset: co požadavek nechal na fotce, doplní rysy.
	job := e.json(http.MethodPost, "/v1/renders", tok, map[string]any{
		"face_id": faceID, "preset_id": "fullbody-anime",
		"attrs": map[string]any{"gender": "woman", "hair_color": "original", "hair_style": "bob"},
	}, http.StatusAccepted)
	rec := e.json(http.MethodGet, "/v1/recipes/"+job["recipe_id"].(string), tok, nil, http.StatusOK)["recipe"].(map[string]any)
	wantAttrs := map[string]any{"gender": "woman", "age": "forties", "beard": "full_beard", "glasses": "glasses", "hair_color": "auburn", "hair_style": "bob"}
	if !reflect.DeepEqual(rec["attrs"], wantAttrs) {
		t.Fatalf("recept stylizovaného renderu = %v", rec["attrs"])
	}
	if !reflect.DeepEqual(rec["from_photo"], []any{"age", "beard", "glasses", "hair_color"}) {
		t.Errorf("from_photo = %v", rec["from_photo"])
	}

	// Rerender je zopakuje beze změny.
	rr := e.json(http.MethodPost, "/v1/renders/rerender", tok, map[string]any{"recipe_id": job["recipe_id"]}, http.StatusAccepted)
	rec2 := e.json(http.MethodGet, "/v1/recipes/"+rr["recipe_id"].(string), tok, nil, http.StatusOK)["recipe"].(map[string]any)
	if !reflect.DeepEqual(rec2["attrs"], wantAttrs) {
		t.Errorf("rerender = %v", rec2["attrs"])
	}

	// Realistický preset bere podobu z fotky, rysy se nedoplňují.
	job = e.json(http.MethodPost, "/v1/renders", tok, map[string]any{
		"face_id": faceID, "preset_id": "fullbody-studio", "attrs": map[string]any{"gender": "man"},
	}, http.StatusAccepted)
	rec = e.json(http.MethodGet, "/v1/recipes/"+job["recipe_id"].(string), tok, nil, http.StatusOK)["recipe"].(map[string]any)
	if !reflect.DeepEqual(rec["attrs"], map[string]any{"gender": "man"}) || rec["from_photo"] != nil {
		t.Errorf("realistický recept = %v", rec)
	}

	// Povinné pohlaví se dál vyžaduje, i když ho rysy znají.
	e.json(http.MethodPost, "/v1/renders", tok, map[string]any{"face_id": faceID, "preset_id": "fullbody-anime"}, http.StatusBadRequest)

	// Metriky lease nesou počet analýz.
	e.comfy.up = true
	for range 3 {
		e.step()
	}
	e.clock.advance(3 * time.Minute)
	e.step()
	if len(e.broker.done) != 1 {
		t.Fatalf("lease nevrácen: %d", len(e.broker.done))
	}
	if m, _ := json.Marshal(e.broker.done[0]); !strings.Contains(string(m), `"traits":1`) {
		t.Errorf("metriky = %s", m)
	}
}

func TestAnalyzeGarbageLeavesEmptyTraits(t *testing.T) {
	e := newEnv(t)
	e.withVL(&fakeVL{reply: `{"age": "teens", "gender": "boy"} a ještě něco`})
	tok := e.device()
	e.consent(tok)
	faceID := e.upload(tok, 201)["face_id"].(string)
	e.step()

	f := e.json(http.MethodGet, "/v1/faces/"+faceID, tok, nil, http.StatusOK)
	if tr, ok := f["traits"].(map[string]any); !ok || len(tr) != 0 {
		t.Fatalf("rysy po nepoužitelné odpovědi = %#v", f["traits"])
	}
	// Bez rysů se stylizovaný recept nemění.
	job := e.json(http.MethodPost, "/v1/renders", tok, map[string]any{
		"face_id": faceID, "preset_id": "fullbody-anime", "attrs": map[string]any{"gender": "man"},
	}, http.StatusAccepted)
	rec := e.json(http.MethodGet, "/v1/recipes/"+job["recipe_id"].(string), tok, nil, http.StatusOK)["recipe"].(map[string]any)
	if !reflect.DeepEqual(rec["attrs"], map[string]any{"gender": "man"}) {
		t.Errorf("recept = %v", rec["attrs"])
	}
}

func TestAnalyzeFailureDoesNotBreakFace(t *testing.T) {
	e := newEnv(t)
	e.withVL(&fakeVL{status: http.StatusServiceUnavailable})
	tok := e.device()
	e.consent(tok)
	faceID := e.upload(tok, 201)["face_id"].(string)
	for range 3 {
		e.step()
	}
	st, err := e.w.API.Queue(context.Background())
	if err != nil || st.Queued["analyze"] != 0 {
		t.Fatalf("fronta po vyčerpání pokusů = %+v, %v", st, err)
	}
	f := e.json(http.MethodGet, "/v1/faces/"+faceID, tok, nil, http.StatusOK)
	if f["traits"] != nil {
		t.Errorf("rysy po selhání = %v", f["traits"])
	}
	// Identita jede dál: render projde.
	e.json(http.MethodPost, "/v1/renders", tok, map[string]any{"face_id": faceID, "preset_id": "studio-headshot"}, http.StatusAccepted)
	if !e.step() {
		t.Fatal("render po selhané analýze neproběhl")
	}
}

func TestWorkerWithoutVLLeavesAnalyzeQueued(t *testing.T) {
	e := newEnv(t)
	tok := e.device()
	e.consent(tok)
	e.upload(tok, 201)
	if e.step() || e.broker.leases != 0 {
		t.Fatalf("worker bez VL si kvůli analýze vzal lease (%d)", e.broker.leases)
	}
}

func TestTunnelsOpenAllAndCloseOnFailure(t *testing.T) {
	var log []string
	mk := func(name string, fail bool) Tunnel {
		return tunnelFunc(func() (Closer, error) {
			if fail {
				return nil, errTest
			}
			log = append(log, "open "+name)
			return closerFunc(func() error { log = append(log, "close "+name); return nil }), nil
		})
	}
	c, err := Tunnels{mk("comfy", false), mk("vl", false)}.Open()
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if got := strings.Join(log, ","); got != "open comfy,open vl,close vl,close comfy" {
		t.Errorf("pořadí = %s", got)
	}
	log = nil
	if _, err := (Tunnels{mk("comfy", false), mk("vl", true)}).Open(); err == nil {
		t.Fatal("selhání druhého tunelu se neprojevilo")
	}
	if got := strings.Join(log, ","); got != "open comfy,close comfy" {
		t.Errorf("po selhání = %s", got)
	}
}

type tunnelFunc func() (Closer, error)

func (f tunnelFunc) Open() (Closer, error) { return f() }

var errTest = &testErr{}

type testErr struct{}

func (*testErr) Error() string { return "tunel spadl" }

func TestShrinkPhotoLimitsSize(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3000, 2000))
	for i := range src.Pix {
		src.Pix[i] = 200
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	out, mime := shrinkPhoto(buf.Bytes(), 1024)
	if mime != "image/jpeg" {
		t.Fatalf("mime = %s", mime)
	}
	img, _, err := image.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 1024 || b.Dy() != 682 {
		t.Errorf("rozměr = %v", b)
	}
	// Formát, který Go nepřečte, jde beze změny.
	if out, _ := shrinkPhoto([]byte("RIFF....WEBP"), 1024); string(out) != "RIFF....WEBP" {
		t.Error("nečitelná fotka se změnila")
	}
}
