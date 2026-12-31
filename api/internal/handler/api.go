package handler

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ol1n/avatar/api/internal/attrs"
	"github.com/ol1n/avatar/api/internal/config"
	"github.com/ol1n/avatar/api/internal/pose"
	"github.com/ol1n/avatar/api/internal/preset"
	"github.com/ol1n/avatar/api/internal/store"
)

// HealthChecker je ComfyUI z pohledu /health. V režimu api je nil:
// API na ComfyUI nikdy nesahá, to dělá jen worker.
type HealthChecker interface {
	Health(ctx context.Context) error
}

// Deps jsou závislosti HTTP vrstvy.
type Deps struct {
	Cfg     *config.Config
	Presets *preset.Store
	Table   *attrs.Table
	Poses   *pose.Library
	Store   *store.Store
	// Comfy je jen v režimu local, kvůli /health.
	Comfy HealthChecker
	// Now je zdroj času. Testy dávají pevné hodiny.
	Now func() time.Time
}

// API sdružuje závislosti HTTP vrstvy.
type API struct {
	cfg     *config.Config
	presets *preset.Store
	table   *attrs.Table
	poses   *pose.Library
	store   *store.Store
	comfy   HealthChecker
	now     func() time.Time

	regLimit *rateLimiter
	// workerSeen je čas posledního požadavku workeru (unix ms) pro /health.
	workerSeen atomic.Int64
}

func New(d Deps) *API {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	return &API{
		cfg:      d.Cfg,
		presets:  d.Presets,
		table:    d.Table,
		poses:    d.Poses,
		store:    d.Store,
		comfy:    d.Comfy,
		now:      now,
		regLimit: newRateLimiter(d.Cfg.DeviceRegsPerHour, time.Hour, now),
	}
}

// Routes registruje endpointy.
func (a *API) Routes(r chi.Router) {
	r.Get("/health", a.health)

	r.Route("/v1", func(r chi.Router) {
		// Veřejné: katalog a registrace zařízení.
		r.Get("/presets", a.listPresets)
		r.Get("/attributes", a.getAttributes)
		r.Post("/devices", a.registerDevice)

		// Všechno ostatní patří zařízení.
		r.Group(func(r chi.Router) {
			r.Use(a.requireDevice)

			r.Post("/consents", a.createConsent)

			r.Post("/faces", a.createFace)
			r.Get("/faces", a.listFaces)
			r.Get("/faces/{faceID}", a.getFace)
			r.Get("/faces/{faceID}/thumb", a.faceThumb)
			r.Delete("/faces/{faceID}", a.deleteFace)

			r.Post("/faces/{faceID}/train", a.startTraining)
			r.Get("/faces/{faceID}/train", a.getTraining)

			r.Post("/renders", a.createRender)
			r.Post("/renders/rerender", a.rerender)
			r.Get("/renders/{jobID}", a.getRender)
			r.Get("/renders/{jobID}/events", a.renderEvents)
			r.Get("/renders/{jobID}/result", a.renderResult)

			r.Get("/recipes/{recipeID}", a.getRecipe)
		})
	})

	r.Route("/worker/v1", func(r chi.Router) {
		r.Use(a.requireWorker)
		r.Get("/queue", a.workerQueue)
		r.Post("/claim", a.workerClaim)
		r.Get("/jobs/{jobID}/inputs/{name}", a.workerInput)
		r.Post("/jobs/{jobID}/heartbeat", a.workerHeartbeat)
		r.Post("/jobs/{jobID}/progress", a.workerProgress)
		r.Post("/jobs/{jobID}/result", a.workerResult)
		r.Post("/jobs/{jobID}/fail", a.workerFail)
		r.Post("/jobs/{jobID}/release", a.workerRelease)
	})

	r.Route("/admin/v1", func(r chi.Router) {
		r.Use(a.requireAdmin)
		r.Get("/stats", a.adminStats)
	})
}

// ---------------------------------------------------------------- health

func (a *API) health(w http.ResponseWriter, r *http.Request) {
	status := map[string]any{
		"status":  "ok",
		"service": "avatar-api",
		"mode":    a.cfg.Mode,
		"presets": len(a.presets.List(false)),
	}

	st, err := a.store.Stats(r.Context())
	if err != nil {
		slog.Error("health: databáze neodpovídá", "err", err)
		status["status"] = "degraded"
		status["db"] = "error"
	} else {
		status["db"] = "ok"
		status["queue"] = map[string]any{"queued": st.Queued, "running": st.Running}
	}

	if seen := a.workerSeen.Load(); seen > 0 {
		status["worker_seen_at"] = time.UnixMilli(seen).UTC()
	}

	// V režimu local je ComfyUI přímá závislost vestavěného workeru —
	// když neběží, API sice odpovídá, ale render neprojde.
	if a.comfy != nil {
		if err := a.comfy.Health(r.Context()); err != nil {
			status["status"] = "degraded"
			status["comfyui"] = err.Error()
		} else {
			status["comfyui"] = "ok"
		}
	}

	if reg := a.presets.Registry(); reg != nil {
		status["license_strict"] = reg.Strict
		status["licenses_verified_at"] = reg.VerifiedAt
	}

	writeJSON(w, http.StatusOK, status)
}

// ---------------------------------------------------------------- presety

type presetDTO struct {
	ID            string            `json:"id"`
	Version       int               `json:"version"`
	Category      string            `json:"category"`
	Label         map[string]string `json:"label,omitempty"`
	SupportsAttrs []string          `json:"supports_attrs"`
	RequiredAttrs []string          `json:"required_attrs,omitempty"`
	Profile       string            `json:"profile"`
	LicenseTier   string            `json:"license_tier"`
	Resolution    preset.Resolution `json:"resolution"`

	// Pose je výchozí póza celotělového presetu. Prázdné = portrét.
	// Klient podle toho pozná, že má smysl nabízet postavu a oblečení,
	// a jakou pózu ukázat jako předvolenou.
	Pose string `json:"pose,omitempty"`
}

func (a *API) listPresets(w http.ResponseWriter, r *http.Request) {
	// Katalog nabízí jen to, co licenční režim povoluje. Blocked a (ve
	// strict režimu) verify presety se uživateli vůbec neukážou.
	list := a.presets.List(true)

	out := make([]presetDTO, 0, len(list))
	for _, p := range list {
		if p.Hidden {
			continue
		}
		dto := presetDTO{
			ID:            p.ID,
			Version:       p.Version,
			Category:      p.Category,
			Label:         p.Label,
			SupportsAttrs: p.SupportsAttrs,
			RequiredAttrs: p.RequiredAttrs,
			Profile:       p.Profile,
			LicenseTier:   string(p.EffectiveTier()),
			Resolution:    p.Res(),
		}
		if p.Pose != nil {
			dto.Pose = p.Pose.Default
		}
		out = append(out, dto)
	}
	writeJSON(w, http.StatusOK, map[string]any{"presets": out})
}

// attributeDTO je atribut tak, jak ho potřebuje editor: co nabídnout
// a jak to pojmenovat. Prompt fragmenty, masky a váhy jsou vnitřek
// serveru a klientovi se neposílají.
type attributeDTO struct {
	Layer        attrs.Layer                  `json:"layer"`
	Type         attrs.Kind                   `json:"type"`
	Group        string                       `json:"group"`
	Order        int                          `json:"order"`
	Label        map[string]string            `json:"label"`
	Range        []float64                    `json:"range,omitempty"`
	Default      any                          `json:"default"`
	Options      []string                     `json:"options,omitempty"`
	OptionLabels map[string]map[string]string `json:"option_labels,omitempty"`
	Max          int                          `json:"max,omitempty"`
}

func (a *API) getAttributes(w http.ResponseWriter, r *http.Request) {
	out := make(map[string]attributeDTO, len(a.table.Attributes))
	for name, at := range a.table.Attributes {
		out[name] = attributeDTO{
			Layer:        at.Layer,
			Type:         at.Type,
			Group:        at.Group,
			Order:        at.Order,
			Label:        at.Label,
			Range:        at.Range,
			Default:      at.Default,
			Options:      at.Options,
			OptionLabels: at.OptionLabels,
			Max:          at.Max,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        a.table.Version,
		"attributes":     out,
		"groups":         a.table.Groups,
		"identity_guard": a.table.IdentityGuard,
	})
}

// ---------------------------------------------------------------- pomocné

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("zápis odpovědi selhal", "err", err)
	}
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// internalErr zaloguje detail a klientovi vrátí jen obecnou hlášku.
func internalErr(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("interní chyba", "path", r.URL.Path, "err", err)
	writeErr(w, http.StatusInternalServerError, "interní chyba serveru")
}

func cleanup(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		slog.Warn("úklid adresáře selhal", "dir", dir, "err", err)
	}
}

func removeFiles(paths []string) {
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			slog.Warn("mazání souboru selhalo", "path", p, "err", err)
		}
	}
}

// randomSeed vrátí náhodný seed. crypto/rand, aby dva současné requesty
// nedostaly stejnou hodnotu.
func randomSeed() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read v Go 1.24+ nikdy nevrací chybu
	// Kladné a v rozsahu, který ComfyUI přijme.
	return int64(binary.LittleEndian.Uint64(b[:]) % (1 << 32))
}
