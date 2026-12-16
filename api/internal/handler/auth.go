package handler

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ol1n/avatar/api/internal/queue"
	"github.com/ol1n/avatar/api/internal/store"
)

type ctxKey int

const deviceKey ctxKey = iota

// deviceID vrátí zařízení přihlášené tokenem (nastavuje requireDevice).
func deviceID(r *http.Request) string {
	id, _ := r.Context().Value(deviceKey).(string)
	return id
}

func bearer(r *http.Request) string {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(tok)
}

// requireDevice ověří `Authorization: Bearer <device_token>`.
func (a *API) requireDevice(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok := bearer(r); tok != "" {
			id, err := a.store.DeviceByToken(r.Context(), tok)
			switch {
			case err == nil:
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), deviceKey, id)))
				return
			case !errors.Is(err, store.ErrNotFound):
				internalErr(w, r, err)
				return
			}
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="avatar"`)
		writeErr(w, http.StatusUnauthorized, "chybí nebo neplatný token zařízení")
	})
}

// tokenEqual porovná tokeny v konstantním čase. Hashování srovná délky,
// takže ani délka tokenu neprosákne.
func tokenEqual(got, want string) bool {
	if want == "" {
		return false
	}
	g, w := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(g[:], w[:]) == 1
}

func (a *API) requireWorker(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !tokenEqual(bearer(r), a.cfg.WorkerToken) {
			writeErr(w, http.StatusUnauthorized, "neplatný token workeru")
			return
		}
		if r.Header.Get(queue.WorkerHeader) == "" {
			writeErr(w, http.StatusBadRequest, "chybí hlavička "+queue.WorkerHeader)
			return
		}
		a.workerSeen.Store(a.now().UnixMilli())
		next.ServeHTTP(w, r)
	})
}

func (a *API) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.AdminToken == "" {
			writeErr(w, http.StatusNotFound, "admin rozhraní je vypnuté")
			return
		}
		if !tokenEqual(bearer(r), a.cfg.AdminToken) {
			writeErr(w, http.StatusUnauthorized, "neplatný admin token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// registerDevice založí zařízení. Token se vrací jen tady, jednou.
func (a *API) registerDevice(w http.ResponseWriter, r *http.Request) {
	if !a.regLimit.allow(clientIP(r)) {
		w.Header().Set("Retry-After", "3600")
		writeErr(w, http.StatusTooManyRequests, "příliš mnoho registrací, zkus to později")
		return
	}
	id, token, err := a.store.CreateDevice(r.Context())
	if err != nil {
		internalErr(w, r, err)
		return
	}
	if err := a.store.Audit(r.Context(), id, "device.register", "", ""); err != nil {
		slog.Warn("audit selhal", "err", err)
	}
	writeJSON(w, http.StatusCreated, map[string]string{"device_id": id, "device_token": token})
}

type consentReq struct {
	Version string `json:"version"`
	Adult   bool   `json:"adult"`
	OwnFace bool   `json:"own_face"`
}

// createConsent zapíše souhlas z obrazovky před prvním uploadem.
func (a *API) createConsent(w http.ResponseWriter, r *http.Request) {
	var req consentReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "nevalidní JSON: "+err.Error())
		return
	}
	req.Version = strings.TrimSpace(req.Version)
	if req.Version == "" || len(req.Version) > 64 {
		writeErr(w, http.StatusBadRequest, "chybí verze souhlasu")
		return
	}
	if !req.Adult || !req.OwnFace {
		writeErr(w, http.StatusBadRequest, "souhlas musí potvrdit 18+ i vlastní obličej")
		return
	}
	if err := a.store.AddConsent(r.Context(), deviceID(r), store.Consent{
		Version: req.Version, Adult: req.Adult, OwnFace: req.OwnFace,
	}); err != nil {
		internalErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"version": req.Version, "accepted": true})
}

func (a *API) adminStats(w http.ResponseWriter, r *http.Request) {
	st, err := a.store.Stats(r.Context())
	if err != nil {
		internalErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// clientIP bere adresu po chimw.RealIP (Caddy posílá CF-Connecting-IP
// jako X-Real-IP).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// rateLimiter je pevné okno na klíč. Stačí na registrace zařízení —
// nejde o přesnost, ale o to, aby nešlo zařízení vyrábět ve smyčce
// a obcházet tak denní limity.
type rateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	now    func() time.Time
	hits   map[string]*rateWindow
}

type rateWindow struct {
	start time.Time
	n     int
}

func newRateLimiter(limit int, window time.Duration, now func() time.Time) *rateLimiter {
	return &rateLimiter{limit: limit, window: window, now: now, hits: map[string]*rateWindow{}}
}

func (l *rateLimiter) allow(key string) bool {
	if l.limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, w := range l.hits {
		if now.Sub(w.start) >= l.window {
			delete(l.hits, k)
		}
	}
	w := l.hits[key]
	if w == nil {
		w = &rateWindow{start: now}
		l.hits[key] = w
	}
	if w.n >= l.limit {
		return false
	}
	w.n++
	return true
}
