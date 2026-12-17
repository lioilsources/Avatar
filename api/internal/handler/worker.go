package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/ol1n/avatar/api/internal/comfy"
	"github.com/ol1n/avatar/api/internal/face"
	"github.com/ol1n/avatar/api/internal/pose"
	"github.com/ol1n/avatar/api/internal/preset"
	"github.com/ol1n/avatar/api/internal/queue"
	"github.com/ol1n/avatar/api/internal/recipe"
	"github.com/ol1n/avatar/api/internal/store"
	"github.com/ol1n/avatar/api/internal/traits"
)

// Rozhraní /worker/v1. Worker si bere joby, stahuje vstupy, hlásí postup
// a nahrává výsledky. API samo na GPU nikdy nečeká.

func workerName(r *http.Request) string { return r.Header.Get(queue.WorkerHeader) }

func (a *API) workerQueue(w http.ResponseWriter, r *http.Request) {
	st, err := a.store.Stats(r.Context())
	if err != nil {
		internalErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, queue.Stats{Queued: st.Queued, Running: st.Running})
}

// workerClaim přidělí job. 204 = není co dělat.
func (a *API) workerClaim(w http.ResponseWriter, r *http.Request) {
	var req queue.ClaimRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "nevalidní JSON: "+err.Error())
		return
	}
	var types []store.JobType
	for _, t := range req.Types {
		switch store.JobType(t) {
		case store.TypeRender, store.TypeTrain, store.TypeDelete, store.TypeAnalyze:
			types = append(types, store.JobType(t))
		default:
			writeErr(w, http.StatusBadRequest, "neznámý typ jobu "+t)
			return
		}
	}

	ctx := r.Context()
	worker := workerName(r)
	// Job, ze kterého nejde sestavit zadání (smazaný preset, zablokovaná
	// licence), skončí chybou a zkusí se další — worker nemá čekat.
	for range 10 {
		j, err := a.store.Claim(ctx, worker, types)
		if err != nil {
			internalErr(w, r, err)
			return
		}
		if j == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		c, err := a.buildClaim(ctx, j)
		if err == nil {
			slog.Info("job přidělen", "job", j.ID, "type", j.Type, "worker", worker, "attempt", j.Attempts)
			writeJSON(w, http.StatusOK, c)
			return
		}
		slog.Error("zadání jobu nejde sestavit", "job", j.ID, "type", j.Type, "err", err)
		if fj, ferr := a.store.Fail(ctx, j.ID, worker, err.Error(), false, a.cfg.MaxAttempts); ferr == nil {
			a.afterTerminal(ctx, fj)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) buildClaim(ctx context.Context, j *store.Job) (*queue.Claim, error) {
	c := &queue.Claim{ID: j.ID, Type: string(j.Type), FaceID: j.FaceID, Attempts: j.Attempts}
	switch j.Type {
	case store.TypeRender:
		spec, err := a.renderSpec(ctx, j)
		if err != nil {
			return nil, err
		}
		c.Render = spec
	case store.TypeTrain:
		var p store.TrainPayload
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return nil, fmt.Errorf("zadání tréninku: %w", err)
		}
		f, err := a.store.GetFace(ctx, "", j.FaceID)
		if err != nil {
			return nil, fmt.Errorf("identita tréninku: %w", err)
		}
		spec := &queue.TrainSpec{Trigger: p.Trigger}
		for i, ph := range f.SourcePhotos {
			spec.Photos = append(spec.Photos, queue.Input{
				Name: fmt.Sprintf("%02d%s", i, filepath.Ext(ph)),
				Path: inputPath(j.ID, fmt.Sprintf("photo-%d", i)),
			})
		}
		c.Train = spec
	case store.TypeDelete:
		var p store.DeletePayload
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return nil, fmt.Errorf("zadání úklidu: %w", err)
		}
		c.Delete = &queue.DeleteSpec{LoRAName: p.LoRAName}
	case store.TypeAnalyze:
		f, err := a.store.GetFace(ctx, "", j.FaceID)
		if err != nil {
			return nil, fmt.Errorf("identita analýzy: %w", err)
		}
		if f.RefCrop == "" {
			return nil, fmt.Errorf("identita %s nemá referenční fotku", f.ID)
		}
		c.Analyze = &queue.AnalyzeSpec{
			Prompt: traits.Prompt(traits.Options(a.table)),
			Photo:  queue.Input{Name: "ref" + strings.ToLower(filepath.Ext(f.RefCrop)), Path: inputPath(j.ID, "ref")},
		}
	}
	return c, nil
}

func inputPath(jobID, name string) string {
	return "/worker/v1/jobs/" + jobID + "/inputs/" + name
}

// RefImageName je jméno, pod kterým worker nahraje referenční fotku do
// ComfyUI. Job delete podle něj fotku na GPU stroji zase smaže.
func RefImageName(faceID, refPath string) string {
	return "avatar_ref_" + faceID + strings.ToLower(filepath.Ext(refPath))
}

// renderInputs vyřeší, co render potřebuje: recept, preset, identitu a pózu.
func (a *API) renderInputs(ctx context.Context, j *store.Job) (*recipe.Recipe, *preset.Preset, *face.Face, *pose.Pose, error) {
	rec, err := a.store.GetRecipe(ctx, "", j.RecipeID)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("recept %s: %w", j.RecipeID, err)
	}
	p, ok := a.presets.Get(rec.PresetID)
	if !ok {
		return nil, nil, nil, nil, fmt.Errorf("preset %s neexistuje", rec.PresetID)
	}
	// Licence se ověřuje i při claimu: preset mohl mezi zařazením
	// a renderem spadnout do blocked.
	if !a.presets.Allowed(p) {
		return nil, nil, nil, nil, fmt.Errorf("preset %s je nedostupný (license_tier=%s)", p.ID, p.EffectiveTier())
	}
	var f *face.Face
	if rec.FaceID != "" {
		f, err = a.store.GetFace(ctx, "", rec.FaceID)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("identita %s: %w", rec.FaceID, err)
		}
	}
	ps, err := comfy.ResolvePose(p, rec, a.poses)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return rec, p, f, ps, nil
}

// renderSpec sestaví ComfyUI graf. Jména vstupních obrázků jsou pevná,
// worker je pod nimi nahraje do ComfyUI před odesláním grafu.
func (a *API) renderSpec(ctx context.Context, j *store.Job) (*queue.RenderSpec, error) {
	rec, p, f, ps, err := a.renderInputs(ctx, j)
	if err != nil {
		return nil, err
	}
	spec := &queue.RenderSpec{RecipeID: rec.ID}

	var refName string
	if f != nil && f.RefCrop != "" {
		refName = RefImageName(f.ID, f.RefCrop)
		spec.Inputs = append(spec.Inputs, queue.Input{Name: refName, Path: inputPath(j.ID, "ref")})
	}
	var poseName string
	if ps != nil {
		res := p.Res()
		// Jméno nese pózu i rozlišení: obsah je pro ně vždy stejný,
		// takže přepis stejným souborem nevadí ani při souběhu.
		poseName = fmt.Sprintf("avatar_pose_%s_%dx%d.png", ps.ID, res.Width, res.Height)
		spec.Inputs = append(spec.Inputs, queue.Input{Name: poseName, Path: inputPath(j.ID, "pose")})
	}

	g, hashes, err := comfy.Build(comfy.BuildInput{
		Preset:        p,
		Recipe:        rec,
		Face:          f,
		Table:         a.table,
		Registry:      a.presets.Registry(),
		RefImageName:  refName,
		Pose:          ps,
		PoseImageName: poseName,
	})
	if err != nil {
		return nil, err
	}

	// Hashe modelů patří do receptu — bez nich nejde poznat, že rerender
	// dal jiný výsledek kvůli výměně modelu (§7.3).
	rec.ModelHashes = hashes
	if err := a.store.PutRecipe(ctx, j.DeviceID, rec); err != nil {
		return nil, err
	}
	spec.Graph = g
	spec.SamplerNodes = g.SamplerNodes()
	return spec, nil
}

// claimedJob načte job, který drží tenhle worker. Jinak 409 — job mezitím
// vypršel, byl zrušen smazáním identity nebo ho má jiný worker.
func (a *API) claimedJob(w http.ResponseWriter, r *http.Request) (*store.Job, bool) {
	j, err := a.store.GetJob(r.Context(), "", chi.URLParam(r, "jobID"))
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "job nenalezen")
		return nil, false
	}
	if err != nil {
		internalErr(w, r, err)
		return nil, false
	}
	if j.Status != store.StatusRunning || j.ClaimedBy != workerName(r) {
		writeErr(w, http.StatusConflict, "job už není přidělený tomuto workeru (stav "+string(j.Status)+")")
		return nil, false
	}
	return j, true
}

// workerInput vydá vstupní soubor jobu: ref, pose nebo photo-N.
func (a *API) workerInput(w http.ResponseWriter, r *http.Request) {
	j, ok := a.claimedJob(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	name := chi.URLParam(r, "name")

	switch {
	case name == "ref" && j.Type == store.TypeRender:
		_, _, f, _, err := a.renderInputs(ctx, j)
		if err != nil || f == nil || f.RefCrop == "" {
			writeErr(w, http.StatusNotFound, "referenční fotka není k dispozici")
			return
		}
		http.ServeFile(w, r, f.RefCrop)

	case name == "ref" && j.Type == store.TypeAnalyze:
		f, err := a.store.GetFace(ctx, "", j.FaceID)
		if err != nil || f.RefCrop == "" {
			writeErr(w, http.StatusNotFound, "referenční fotka není k dispozici")
			return
		}
		http.ServeFile(w, r, f.RefCrop)

	case name == "pose" && j.Type == store.TypeRender:
		_, p, _, ps, err := a.renderInputs(ctx, j)
		if err != nil || ps == nil {
			writeErr(w, http.StatusNotFound, "render nemá pózu")
			return
		}
		res := p.Res()
		data, err := ps.PNG(res.Width, res.Height)
		if err != nil {
			internalErr(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Write(data) //nolint:errcheck

	case strings.HasPrefix(name, "photo-") && j.Type == store.TypeTrain:
		i, err := strconv.Atoi(strings.TrimPrefix(name, "photo-"))
		f, ferr := a.store.GetFace(ctx, "", j.FaceID)
		if err != nil || ferr != nil || i < 0 || i >= len(f.SourcePhotos) {
			writeErr(w, http.StatusNotFound, "fotka nenalezena")
			return
		}
		http.ServeFile(w, r, f.SourcePhotos[i])

	default:
		writeErr(w, http.StatusNotFound, "neznámý vstup "+name)
	}
}

func (a *API) workerHeartbeat(w http.ResponseWriter, r *http.Request) {
	err := a.store.Heartbeat(r.Context(), chi.URLParam(r, "jobID"), workerName(r))
	a.writeStoreResult(w, r, err)
}

func (a *API) workerProgress(w http.ResponseWriter, r *http.Request) {
	var p queue.Progress
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&p); err != nil {
		writeErr(w, http.StatusBadRequest, "nevalidní JSON: "+err.Error())
		return
	}
	_, err := a.store.SetProgress(r.Context(), chi.URLParam(r, "jobID"), workerName(r), store.Progress{
		Percent: min(max(p.Percent, 0), 100), Stage: truncate(p.Stage, 120), Step: p.Step, Steps: p.Steps,
	})
	a.writeStoreResult(w, r, err)
}

func (a *API) writeStoreResult(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "job nenalezen")
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		internalErr(w, r, err)
	}
}

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// loraNameRe hlídá jméno LoRA od workeru: jde do grafu a do příkazu
// rm na GPU stroji, takže nesmí obsahovat nic jiného než očekávaný tvar.
var loraNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9_-]+\.safetensors$`)

// workerResult přijme výsledek: PNG u renderu, JSON u tréninku a úklidu.
func (a *API) workerResult(w http.ResponseWriter, r *http.Request) {
	j, ok := a.claimedJob(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	worker := workerName(r)

	switch j.Type {
	case store.TypeRender:
		data, err := io.ReadAll(io.LimitReader(r.Body, a.cfg.MaxResultBytes+1))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "čtení výsledku: "+err.Error())
			return
		}
		if int64(len(data)) > a.cfg.MaxResultBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, "výsledek je větší než limit")
			return
		}
		if !bytes.HasPrefix(data, pngMagic) {
			writeErr(w, http.StatusBadRequest, "výsledek není PNG")
			return
		}
		out := filepath.Join(a.cfg.RendersDir(), j.ID+".png")
		if err := os.WriteFile(out, data, 0o644); err != nil {
			internalErr(w, r, err)
			return
		}
		if _, err := a.store.Complete(ctx, j.ID, worker, out); err != nil {
			removeFiles([]string{out})
			a.writeStoreResult(w, r, err)
			return
		}
		slog.Info("render hotov", "job", j.ID, "bytes", len(data), "worker", worker)

	case store.TypeTrain:
		var res queue.TrainResult
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&res); err != nil {
			writeErr(w, http.StatusBadRequest, "nevalidní JSON: "+err.Error())
			return
		}
		if !loraNameRe.MatchString(res.LoRAName) {
			writeErr(w, http.StatusBadRequest, "nečekané jméno LoRA "+res.LoRAName)
			return
		}
		err := a.store.UpgradeFace(ctx, j.FaceID, res.LoRAName, res.Trigger)
		if errors.Is(err, store.ErrNotFound) {
			// Identita zmizela během tréninku. LoRA na GPU stroji nesmí
			// zůstat bez vlastníka (GDPR) — zařadí se její smazání.
			cj, cerr := a.store.EnqueueCleanup(ctx, j.FaceID, res.LoRAName)
			if cerr != nil {
				internalErr(w, r, cerr)
				return
			}
			slog.Warn("trénink doběhl po smazání identity, LoRA jde ke smazání", "face", j.FaceID, "cleanup_job", cj.ID)
		} else if err != nil {
			internalErr(w, r, err)
			return
		}
		done, err := a.store.Complete(ctx, j.ID, worker, "")
		if err != nil {
			a.writeStoreResult(w, r, err)
			return
		}
		slog.Info("LoRA natrénována, identita povýšena na face_v2", "face", j.FaceID, "lora", res.LoRAName, "size_mb", res.SizeMB)
		a.afterTerminal(ctx, done)

	case store.TypeDelete:
		if _, err := a.store.Complete(ctx, j.ID, worker, ""); err != nil {
			a.writeStoreResult(w, r, err)
			return
		}
		if err := a.store.Audit(ctx, j.DeviceID, "face.cleanup", j.FaceID, "worker="+worker); err != nil {
			slog.Warn("audit selhal", "err", err)
		}
		slog.Info("úklid identity na GPU stroji hotov", "face", j.FaceID)

	case store.TypeAnalyze:
		var res queue.AnalyzeResult
		if err := json.NewDecoder(io.LimitReader(r.Body, 65536)).Decode(&res); err != nil {
			writeErr(w, http.StatusBadRequest, "nevalidní JSON: "+err.Error())
			return
		}
		// Co model vrátil mimo povolené volby, tady vypadne. Nepoužitelná
		// odpověď není chyba: identita dostane prázdné rysy a jede dál.
		found := traits.Parse(res.Content, traits.Options(a.table))
		err := a.store.SetFaceTraits(ctx, j.FaceID, found)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			internalErr(w, r, err)
			return
		}
		if _, err := a.store.Complete(ctx, j.ID, worker, ""); err != nil {
			a.writeStoreResult(w, r, err)
			return
		}
		if len(found) == 0 {
			slog.Warn("analýza selfie nenašla žádné rysy", "face", j.FaceID, "raw_len", len(res.Content))
		}
		// Hodnoty rysů jsou odvozený údaj z fotky — do logu jen jejich počet.
		slog.Info("rysy ze selfie uloženy", "face", j.FaceID, "count", len(found))
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) workerFail(w http.ResponseWriter, r *http.Request) {
	var req queue.FailRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "nevalidní JSON: "+err.Error())
		return
	}
	msg := truncate(req.Error, 500)
	if msg == "" {
		msg = "worker neuvedl důvod"
	}
	j, err := a.store.Fail(r.Context(), chi.URLParam(r, "jobID"), workerName(r), msg, req.Retry, a.cfg.MaxAttempts)
	if err == nil {
		slog.Warn("job selhal", "job", j.ID, "type", j.Type, "status", j.Status, "attempts", j.Attempts, "err", msg)
		a.afterTerminal(r.Context(), j)
	}
	a.writeStoreResult(w, r, err)
}

func (a *API) workerRelease(w http.ResponseWriter, r *http.Request) {
	_, err := a.store.Release(r.Context(), chi.URLParam(r, "jobID"), workerName(r))
	a.writeStoreResult(w, r, err)
}

// afterTerminal provede retenci po skončeném tréninku: hotovém i selhaném.
func (a *API) afterTerminal(ctx context.Context, j *store.Job) {
	if j == nil || j.Type != store.TypeTrain || !j.Status.Terminal() {
		return
	}
	a.prunePhotos(ctx, j.FaceID)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Ořez po runách, ať nevznikne rozbité UTF-8.
	r := []rune(s)
	for len(string(r)) > n {
		r = r[:len(r)-1]
	}
	return string(r)
}
