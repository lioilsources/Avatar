package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ol1n/avatar/api/internal/attrs"
	"github.com/ol1n/avatar/api/internal/face"
	"github.com/ol1n/avatar/api/internal/preset"
	"github.com/ol1n/avatar/api/internal/recipe"
	"github.com/ol1n/avatar/api/internal/store"
	"github.com/ol1n/avatar/api/internal/traits"
)

// stageWaitingForGPU je stav jobu, který čeká, až si ho vezme worker.
// GPU stroj se půjčuje přes broker, takže to může chvíli trvat.
const stageWaitingForGPU = "čeká na GPU"

type createRenderReq struct {
	FaceID   string       `json:"face_id"`
	PresetID string       `json:"preset_id"`
	Attrs    attrs.Vector `json:"attrs"`
	Seed     *int64       `json:"seed"`
	ParentID string       `json:"parent_recipe_id,omitempty"`
}

// allowedPreset najde preset a ověří licenci. Kontrola i tady, ne jen ve
// výpisu — klient si mohl id presetu zapamatovat z doby, kdy byl povolený.
func (a *API) allowedPreset(w http.ResponseWriter, id string) (*preset.Preset, bool) {
	p, ok := a.presets.Get(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "preset "+id+" neexistuje")
		return nil, false
	}
	if !a.presets.Allowed(p) {
		writeErr(w, http.StatusForbidden,
			fmt.Sprintf("preset %s je nedostupný (license_tier=%s)", p.ID, p.EffectiveTier()))
		return nil, false
	}
	return p, true
}

// renderQuota vrátí false (a odpoví 429), když zařízení vyčerpalo denní rendery.
func (a *API) renderQuota(w http.ResponseWriter, r *http.Request) bool {
	n, err := a.store.CountJobsSince(r.Context(), deviceID(r), store.TypeRender, a.now().Add(-24*time.Hour))
	if err != nil {
		internalErr(w, r, err)
		return false
	}
	if n >= a.cfg.RendersPerDay {
		writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("limit %d renderů za den", a.cfg.RendersPerDay))
		return false
	}
	return true
}

// enqueueRender uloží recept a zařadí render. Graf se staví až při
// claimu, aby použil aktuální verzi identity.
func (a *API) enqueueRender(r *http.Request, rec *recipe.Recipe) (*store.Job, error) {
	dev := deviceID(r)
	if err := a.store.PutRecipe(r.Context(), dev, rec); err != nil {
		return nil, err
	}
	job := &store.Job{
		ID:       uuid.NewString(),
		DeviceID: dev,
		Type:     store.TypeRender,
		FaceID:   rec.FaceID,
		RecipeID: rec.ID,
		PresetID: rec.PresetID,
	}
	if err := a.store.CreateJob(r.Context(), job); err != nil {
		return nil, err
	}
	return job, nil
}

func (a *API) createRender(w http.ResponseWriter, r *http.Request) {
	var req createRenderReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "nevalidní JSON: "+err.Error())
		return
	}

	p, ok := a.allowedPreset(w, req.PresetID)
	if !ok {
		return
	}

	var f *face.Face
	if req.FaceID != "" {
		var err error
		f, err = a.store.GetFace(r.Context(), deviceID(r), req.FaceID)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "identita "+req.FaceID+" neexistuje")
			return
		}
		if err != nil {
			internalErr(w, r, err)
			return
		}
	}

	supported := map[string]bool{}
	for _, s := range p.SupportsAttrs {
		supported[s] = true
	}
	if err := a.table.Validate(req.Attrs, supported); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	for _, name := range p.RequiredAttrs {
		at, ok := a.table.Get(name)
		if v, set := req.Attrs[name]; !set || (ok && !at.Changed(v)) {
			writeErr(w, http.StatusBadRequest, "preset "+p.ID+" vyžaduje atribut "+name)
			return
		}
	}
	if !a.renderQuota(w, r) {
		return
	}

	// Stylizovaný model podobu z IP-Adapteru neudrží a „podle fotky“
	// nevidí. Co požadavek nechal na fotce, doplní rysy přečtené ze selfie.
	// Výsledek jde do receptu, takže rerender vyjde stejně.
	vec := req.Attrs
	var fromPhoto []string
	if f != nil && p.Category != "realistic" && len(f.Traits) > 0 {
		vec, fromPhoto = traits.Fill(req.Attrs, f.Traits, a.table, supported)
	}

	// Vrstvy geometry a mask zatím nemají vykonavatele. Prompt fallback
	// sice něco udělá, ale slabě — ať klient ví, že to zatím není ono.
	// Vrstvy prompt a control (póza) se vynucují naplno.
	var degraded []string
	for name := range req.Attrs {
		at, ok := a.table.Get(name)
		if ok && (at.Layer == attrs.LayerGeometry || at.Layer == attrs.LayerMask) {
			degraded = append(degraded, name)
		}
	}
	sort.Strings(degraded)

	seed := randomSeed()
	if req.Seed != nil {
		seed = *req.Seed
	}

	rec := &recipe.Recipe{
		ID:            uuid.NewString(),
		FaceID:        req.FaceID,
		PresetID:      p.ID,
		PresetVersion: p.Version,
		Attrs:         vec,
		FromPhoto:     fromPhoto,
		Seed:          seed,
		CreatedAt:     a.now(),
		ParentID:      req.ParentID,
	}
	if f != nil {
		rec.FaceVersion = int(f.Version())
	}
	job, err := a.enqueueRender(r, rec)
	if err != nil {
		internalErr(w, r, err)
		return
	}

	resp := map[string]any{
		"job_id":    job.ID,
		"recipe_id": rec.ID,
		"seed":      seed,
		"status":    store.StatusQueued,
		"stage":     stageWaitingForGPU,
		"events":    fmt.Sprintf("%s/v1/renders/%s/events", a.cfg.PublicBaseURL, job.ID),
	}
	if len(fromPhoto) > 0 {
		resp["from_photo"] = fromPhoto
	}
	if len(degraded) > 0 {
		resp["degraded_attrs"] = degraded
		resp["degraded_note"] = "atributy vrstev geometry/mask jedou zatím jen přes prompt — přesné vynucení přijde ve Fázi 2"
	}
	if score := a.table.GuardScore(req.Attrs); score > a.table.IdentityGuard.WarnThreshold {
		resp["identity_warning"] = fmt.Sprintf(
			"součet změn %.1f překračuje práh %.1f — podobnost se může ztrácet",
			score, a.table.IdentityGuard.WarnThreshold)
	}

	writeJSON(w, http.StatusAccepted, resp)
}

// renderJob načte render job zařízení; cizí nebo neexistující = 404.
func (a *API) renderJob(w http.ResponseWriter, r *http.Request) (*store.Job, bool) {
	j, err := a.store.GetJob(r.Context(), deviceID(r), chi.URLParam(r, "jobID"))
	if err == nil && j.Type != store.TypeRender {
		err = store.ErrNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "job nenalezen")
		return nil, false
	}
	if err != nil {
		internalErr(w, r, err)
		return nil, false
	}
	return j, true
}

func (a *API) getRender(w http.ResponseWriter, r *http.Request) {
	j, ok := a.renderJob(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, jobDTO(j, a.cfg.PublicBaseURL))
}

// renderEvents streamuje postup renderu přes SSE.
func (a *API) renderEvents(w http.ResponseWriter, r *http.Request) {
	j, ok := a.renderJob(w, r)
	if !ok {
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "server neumí streamovat")
		return
	}

	// Odběr dřív než čtení stavu: změna mezi čtením a odběrem by se jinak ztratila.
	ch, unsubscribe := a.store.Hub().Subscribe(j.ID)
	defer unsubscribe()
	if cur, err := a.store.GetJob(r.Context(), deviceID(r), j.ID); err == nil {
		j = cur
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// Vypnutí bufferování na proxy — bez toho Cloudflare/Caddy drží
	// události a SSE ztrácí smysl.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(j *store.Job) bool {
		b, err := json.Marshal(jobDTO(j, a.cfg.PublicBaseURL))
		if err != nil {
			return true
		}
		fmt.Fprintf(w, "event: progress\ndata: %s\n\n", b) //nolint:errcheck
		if j.Status.Terminal() {
			fmt.Fprint(w, "event: end\ndata: {}\n\n") //nolint:errcheck
			flusher.Flush()
			return false
		}
		flusher.Flush()
		return true
	}
	if !send(j) {
		return
	}

	// Heartbeat drží spojení otevřené přes proxy s idle timeoutem.
	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			fmt.Fprint(w, ": beat\n\n") //nolint:errcheck
			flusher.Flush()
		case upd := <-ch:
			if !send(&upd) {
				return
			}
		}
	}
}

func (a *API) renderResult(w http.ResponseWriter, r *http.Request) {
	j, ok := a.renderJob(w, r)
	if !ok {
		return
	}
	if j.Status != store.StatusDone {
		writeErr(w, http.StatusConflict, "render ještě není hotový (stav: "+string(j.Status)+")")
		return
	}
	if j.ResultExpired {
		writeErr(w, http.StatusGone, "výsledek byl po uplynutí retence smazán; zrenderuj recept znovu")
		return
	}
	if j.ResultPath == "" {
		writeErr(w, http.StatusGone, "výsledek už neexistuje")
		return
	}

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, j.ResultPath)
}

func (a *API) getRecipe(w http.ResponseWriter, r *http.Request) {
	rec, err := a.store.GetRecipe(r.Context(), deviceID(r), chi.URLParam(r, "recipeID"))
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "recept nenalezen")
		return
	}
	if err != nil {
		internalErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"recipe":      rec,
		"fingerprint": rec.Fingerprint(),
	})
}

func jobDTO(j *store.Job, baseURL string) map[string]any {
	stage := j.Stage
	if j.Status == store.StatusQueued {
		stage = stageWaitingForGPU
	}
	out := map[string]any{
		"job_id":     j.ID,
		"recipe_id":  j.RecipeID,
		"preset_id":  j.PresetID,
		"status":     j.Status,
		"percent":    j.Percent,
		"stage":      stage,
		"created_at": j.Created,
	}
	if j.Error != "" && j.Status == store.StatusError {
		out["error"] = j.Error
	}
	if j.Status == store.StatusDone {
		if !j.ResultExpired {
			out["result_url"] = fmt.Sprintf("%s/v1/renders/%s/result", baseURL, j.ID)
		}
		out["duration_ms"] = j.Duration().Milliseconds()
	}
	return out
}

// ---------------------------------------------------------------- rerender

type rerenderReq struct {
	RecipeID string `json:"recipe_id"`
	// PresetOverride umožní zrenderovat tentýž vzhled jiným profilem
	// (např. preview → final). Prázdné = původní preset.
	PresetOverride string `json:"preset_id,omitempty"`
}

// rerender zrenderuje uložený recept znovu (§7.3).
//
// Hlavní důvod, proč recepty existují: po dotrénování LoRA se stejný
// recept vyrenderuje s face_v2, tedy výrazně podobněji — a uživatel
// za to nic nedělá. Recept se přitom nemění, mění se jen identita,
// na kterou odkazuje.
func (a *API) rerender(w http.ResponseWriter, r *http.Request) {
	var req rerenderReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "nevalidní JSON: "+err.Error())
		return
	}

	rec, err := a.store.GetRecipe(r.Context(), deviceID(r), req.RecipeID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "recept nenalezen")
		return
	}
	if err != nil {
		internalErr(w, r, err)
		return
	}

	presetID := rec.PresetID
	if req.PresetOverride != "" {
		presetID = req.PresetOverride
	}
	// Preset mohl mezitím spadnout do blocked (změna licence). Rerender
	// starého receptu to nesmí obejít.
	p, ok := a.allowedPreset(w, presetID)
	if !ok {
		return
	}

	var f *face.Face
	if rec.FaceID != "" {
		f, err = a.store.GetFace(r.Context(), deviceID(r), rec.FaceID)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "identita receptu už neexistuje")
			return
		}
		if err != nil {
			internalErr(w, r, err)
			return
		}
	}
	if !a.renderQuota(w, r) {
		return
	}

	// Nový recept se stejnými vstupy, ale aktuální verzí identity —
	// původní zůstává v historii nedotčený.
	fresh := &recipe.Recipe{
		ID:            uuid.NewString(),
		FaceID:        rec.FaceID,
		PresetID:      p.ID,
		PresetVersion: p.Version,
		Attrs:         rec.Attrs,
		FromPhoto:     rec.FromPhoto,
		Seed:          rec.Seed,
		CreatedAt:     a.now(),
		ParentID:      rec.ID,
	}
	if f != nil {
		fresh.FaceVersion = int(f.Version())
	}
	job, err := a.enqueueRender(r, fresh)
	if err != nil {
		internalErr(w, r, err)
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"job_id":           job.ID,
		"recipe_id":        fresh.ID,
		"parent_recipe_id": rec.ID,
		"seed":             fresh.Seed,
		"status":           store.StatusQueued,
		"stage":            stageWaitingForGPU,
		"face_version_was": rec.FaceVersion,
		"face_version_now": fresh.FaceVersion,
		"upgraded":         fresh.FaceVersion > rec.FaceVersion,
		"events":           fmt.Sprintf("%s/v1/renders/%s/events", a.cfg.PublicBaseURL, job.ID),
	})
}
