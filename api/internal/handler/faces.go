package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ol1n/avatar/api/internal/face"
	"github.com/ol1n/avatar/api/internal/store"
)

// ---------------------------------------------------------------- identita

func (a *API) createFace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev := deviceID(r)

	// Biometrický údaj se bez souhlasu vůbec nepřijme.
	ok, err := a.store.HasConsent(ctx, dev)
	if err != nil {
		internalErr(w, r, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusForbidden, "chybí souhlas (POST /v1/consents)")
		return
	}
	n, err := a.store.CountFaces(ctx, dev)
	if err != nil {
		internalErr(w, r, err)
		return
	}
	if n >= a.cfg.MaxFacesPerDevice {
		// code dovolí appce nabídnout rovnou výběr identity ke smazání.
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": fmt.Sprintf("Máš už %d identity, víc se nevejde. Starou smažeš v menu ⋯ → Moje identity.", a.cfg.MaxFacesPerDevice),
			"code":  "face_limit",
			"limit": a.cfg.MaxFacesPerDevice,
		})
		return
	}

	// Strop celého těla: všechny fotky plus rezerva na hlavičky multipartu.
	r.Body = http.MaxBytesReader(w, r.Body, a.cfg.MaxUploadBytes*int64(a.cfg.MaxPhotos)+1<<20)
	if err := r.ParseMultipartForm(a.cfg.MaxUploadBytes * int64(a.cfg.MaxPhotos)); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "upload je větší než povolený limit")
			return
		}
		writeErr(w, http.StatusBadRequest, "nepodařilo se přečíst upload: "+err.Error())
		return
	}
	defer r.MultipartForm.RemoveAll() //nolint:errcheck

	files := r.MultipartForm.File["photos"]
	if len(files) == 0 {
		writeErr(w, http.StatusBadRequest, "chybí soubory pod klíčem 'photos'")
		return
	}
	if len(files) > a.cfg.MaxPhotos {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("maximálně %d fotek, přišlo %d", a.cfg.MaxPhotos, len(files)))
		return
	}

	faceID := uuid.NewString()
	dir := filepath.Join(a.cfg.FacesDir(), faceID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		internalErr(w, r, err)
		return
	}

	f := &face.Face{ID: faceID, DeviceID: dev, TrainState: face.TrainNone}

	for i, fh := range files {
		if fh.Size > a.cfg.MaxUploadBytes {
			cleanup(dir)
			writeErr(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("fotka %s má %d B, limit je %d B", fh.Filename, fh.Size, a.cfg.MaxUploadBytes))
			return
		}

		ext := strings.ToLower(filepath.Ext(fh.Filename))
		if ext != ".jpg" && ext != ".jpeg" && ext != ".png" && ext != ".webp" {
			cleanup(dir)
			writeErr(w, http.StatusBadRequest, "podporované formáty: jpg, png, webp (přišlo "+ext+")")
			return
		}

		dst := filepath.Join(dir, fmt.Sprintf("%02d%s", i, ext))
		if err := saveUpload(fh.Open, dst, a.cfg.MaxUploadBytes); err != nil {
			cleanup(dir)
			internalErr(w, r, err)
			return
		}
		f.SourcePhotos = append(f.SourcePhotos, dst)
	}

	// Fáze 0: jako referenční výřez se bere první fotka tak, jak přišla.
	// Quality gate běží na zařízení (§3.1), MediaPipe analýza a skutečný
	// crop podle landmarků přijdou ve Fázi 2.
	f.RefCrop = f.SourcePhotos[0]

	if err := a.store.CreateFace(ctx, f); err != nil {
		cleanup(dir)
		internalErr(w, r, err)
		return
	}
	slog.Info("identita vytvořena", "face_id", faceID, "photos", len(f.SourcePhotos))

	// Čtení rysů ze selfie jde do fronty hned. Je to jen pomůcka pro
	// stylizované presety — když se nezařadí, identita platí dál.
	analyze := &store.Job{ID: uuid.NewString(), DeviceID: dev, Type: store.TypeAnalyze, FaceID: faceID}
	if err := a.store.CreateJob(ctx, analyze); err != nil {
		slog.Error("analýzu selfie se nepodařilo zařadit", "face_id", faceID, "err", err)
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"face_id":     f.ID,
		"photos":      len(f.SourcePhotos),
		"version":     f.Version(),
		"train_state": f.TrainState,
	})
}

func saveUpload[F io.ReadCloser](open func() (F, error), dst string, limit int64) error {
	src, err := open()
	if err != nil {
		return fmt.Errorf("otevření uploadu: %w", err)
	}
	defer src.Close() //nolint:errcheck

	out, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("zápis fotky: %w", err)
	}
	if _, err := io.Copy(out, io.LimitReader(src, limit)); err != nil {
		out.Close() //nolint:errcheck
		return fmt.Errorf("zápis fotky: %w", err)
	}
	return out.Close()
}

func (a *API) getFace(w http.ResponseWriter, r *http.Request) {
	f, err := a.store.GetFace(r.Context(), deviceID(r), chi.URLParam(r, "faceID"))
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "identita nenalezena")
		return
	}
	if err != nil {
		internalErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, faceView(f))
}

func faceView(f *face.Face) map[string]any {
	return map[string]any{
		"face_id":       f.ID,
		"version":       f.Version(),
		"photos":        len(f.SourcePhotos),
		"photos_pruned": !f.PhotosPrunedAt.IsZero(),
		"train_state":   f.TrainState,
		"created_at":    f.CreatedAt,
		// null = analýza selfie ještě nedoběhla; {} = nic jistého nenašla.
		"traits": f.Traits,
	}
}

// listFaces vrátí identity zařízení i limit, aby si appka mohla vybrat,
// kterou smazat. Server je zdroj pravdy: appka po reinstalaci nebo obnově
// zálohy nemusí znát všechny identity, které zabírají limit.
func (a *API) listFaces(w http.ResponseWriter, r *http.Request) {
	faces, err := a.store.ListFaces(r.Context(), deviceID(r))
	if err != nil {
		internalErr(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(faces))
	for _, f := range faces {
		out = append(out, faceView(f))
	}
	writeJSON(w, http.StatusOK, map[string]any{"faces": out, "limit": a.cfg.MaxFacesPerDevice})
}

// faceThumb pošle referenční fotku identity, jen jejímu zařízení. Appka z ní
// ukáže náhled, aby uživatel poznal, kterou identitu maže.
func (a *API) faceThumb(w http.ResponseWriter, r *http.Request) {
	f, err := a.store.GetFace(r.Context(), deviceID(r), chi.URLParam(r, "faceID"))
	if errors.Is(err, store.ErrNotFound) || (err == nil && f.RefCrop == "") {
		writeErr(w, http.StatusNotFound, "identita nenalezena")
		return
	}
	if err != nil {
		internalErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, f.RefCrop)
}

// deleteFace maže identitu. Je to biometrický údaj podle GDPR čl. 9 —
// mazání musí zahrnout i odvozená data (§12). Soubory na API mizí hned,
// LoRA a pracovní soubory na GPU stroji smaže worker jobem delete.
func (a *API) deleteFace(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "faceID")
	res, err := a.store.DeleteFace(r.Context(), deviceID(r), id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "identita nenalezena")
		return
	}
	if err != nil {
		internalErr(w, r, err)
		return
	}

	cleanup(filepath.Join(a.cfg.FacesDir(), id))
	removeFiles(res.ResultPaths)

	slog.Info("identita smazána", "face_id", id, "results", len(res.ResultPaths), "cleanup_job", res.Cleanup.ID)
	w.WriteHeader(http.StatusNoContent)
}

// prunePhotos je retence: po tréninku (hotovém i selhaném) zůstane jen
// RefCrop, bez kterého by další rendery neměly identitu.
func (a *API) prunePhotos(ctx context.Context, faceID string) {
	removed, err := a.store.PrunePhotos(ctx, faceID)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err != nil {
		slog.Error("retence fotek selhala", "face_id", faceID, "err", err)
		return
	}
	removeFiles(removed)
	slog.Info("zdrojové fotky smazány (retence)", "face_id", faceID, "removed", len(removed))
}

// ---------------------------------------------------------------- trénink

// startTraining zařadí trénink per-user LoRA (§4.2).
//
// Vrací se okamžitě. Trénink běží na workeru a nesmí blokovat nic —
// dokud nedoběhne, appka jede na instant tracku (§9.1 krok 3).
func (a *API) startTraining(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev := deviceID(r)
	faceID := chi.URLParam(r, "faceID")
	f, err := a.store.GetFace(ctx, dev, faceID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "identita nenalezena")
		return
	}
	if err != nil {
		internalErr(w, r, err)
		return
	}

	if f.TrainState == face.TrainRunning || f.TrainState == face.TrainQueued {
		writeErr(w, http.StatusConflict, "trénink už běží")
		return
	}
	if !f.PhotosPrunedAt.IsZero() {
		writeErr(w, http.StatusConflict, "zdrojové fotky už byly smazány (retence); pro nový trénink nahraj identitu znovu")
		return
	}
	if len(f.SourcePhotos) == 0 {
		writeErr(w, http.StatusBadRequest, "identita nemá žádné fotky")
		return
	}
	n, err := a.store.CountJobsSince(ctx, dev, store.TypeTrain, a.now().Add(-24*time.Hour))
	if err != nil {
		internalErr(w, r, err)
		return
	}
	if n >= a.cfg.TrainingsPerDay {
		writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("limit %d tréninků za den", a.cfg.TrainingsPerDay))
		return
	}

	// Rare token, na který se identita naváže. Odvozený z face_id, aby
	// dvě LoRA v jednom promptu nekolidovaly.
	trigger := "ohwx" + strings.ReplaceAll(faceID[:8], "-", "") + " person"
	payload, _ := json.Marshal(store.TrainPayload{Trigger: trigger})

	job := &store.Job{
		ID:       uuid.NewString(),
		DeviceID: dev,
		Type:     store.TypeTrain,
		FaceID:   faceID,
		Payload:  payload,
	}
	if err := a.store.CreateJob(ctx, job); err != nil {
		internalErr(w, r, err)
		return
	}
	slog.Info("trénink zařazen", "face", faceID, "job", job.ID, "photos", len(f.SourcePhotos))

	writeJSON(w, http.StatusAccepted, map[string]any{
		"train_job_id": job.ID,
		"face_id":      faceID,
		"state":        face.TrainQueued,
		"steps":        0,
		"trigger":      trigger,
		"note":         "appka mezitím jede na instant tracku; po dokončení se recepty rerendrují ve vyšší kvalitě",
	})
}

func (a *API) getTraining(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	faceID := chi.URLParam(r, "faceID")
	f, err := a.store.GetFace(ctx, deviceID(r), faceID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "identita nenalezena")
		return
	}
	if err != nil {
		internalErr(w, r, err)
		return
	}

	out := map[string]any{
		"face_id":      faceID,
		"face_version": f.Version(),
		"train_state":  f.TrainState,
	}
	j, err := a.store.LatestJob(ctx, faceID, store.TypeTrain)
	switch {
	case err == nil:
		out["job"] = trainJobDTO(j)
	case !errors.Is(err, store.ErrNotFound):
		internalErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func trainJobDTO(j *store.Job) map[string]any {
	state := map[store.Status]face.TrainState{
		store.StatusQueued:  face.TrainQueued,
		store.StatusRunning: face.TrainRunning,
		store.StatusDone:    face.TrainDone,
		store.StatusError:   face.TrainFailed,
	}[j.Status]
	out := map[string]any{
		"id":         j.ID,
		"face_id":    j.FaceID,
		"state":      state,
		"percent":    j.Percent,
		"step":       j.Step,
		"steps":      j.Steps,
		"created_at": j.Created,
	}
	if j.Status == store.StatusQueued {
		out["stage"] = stageWaitingForGPU
	}
	if j.Error != "" {
		out["error"] = j.Error
	}
	return out
}
