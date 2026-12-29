package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ol1n/avatar/api/internal/attrs"
	"github.com/ol1n/avatar/api/internal/preset"
)

// catalogAPI je API jen s katalogem (presety + atributy). Bez front,
// ComfyUI a tréninku — endpointy katalogu na ně nesahají.
func catalogAPI(t *testing.T) *API {
	t.Helper()
	data := filepath.Join("..", "..", "..", "data")
	ps, err := preset.NewStore(filepath.Join(data, "presets"), filepath.Join(data, "licenses.yaml"))
	if err != nil {
		t.Fatalf("preset store: %v", err)
	}
	tb, err := attrs.Load(filepath.Join(data, "attributes.yaml"))
	if err != nil {
		t.Fatalf("attrs: %v", err)
	}
	return &API{presets: ps, table: tb}
}

func getJSON(t *testing.T, h http.HandlerFunc, into any) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if err := json.Unmarshal([]byte(body), into); err != nil {
		t.Fatalf("odpověď není JSON: %v", err)
	}
	return body
}

// TestAttributesEndpointServesEditorShape: editor potřebuje vědět, co
// nabídnout a jak to pojmenovat — a nic víc.
func TestAttributesEndpointServesEditorShape(t *testing.T) {
	a := catalogAPI(t)

	var out struct {
		Attributes map[string]struct {
			Layer        string                       `json:"layer"`
			Type         string                       `json:"type"`
			Group        string                       `json:"group"`
			Label        map[string]string            `json:"label"`
			Default      any                          `json:"default"`
			Options      []string                     `json:"options"`
			OptionLabels map[string]map[string]string `json:"option_labels"`
			Range        []float64                    `json:"range"`
			Max          int                          `json:"max"`
		} `json:"attributes"`
		Groups []struct {
			ID    string            `json:"id"`
			Label map[string]string `json:"label"`
		} `json:"groups"`
		IdentityGuard struct {
			Warn float64 `json:"warn_threshold"`
		} `json:"identity_guard"`
	}
	body := getJSON(t, a.getAttributes, &out)

	outfit, ok := out.Attributes["outfit"]
	if !ok {
		t.Fatal("atribut outfit v odpovědi chybí")
	}
	if outfit.Type != "discrete" || outfit.Group != "outfit" || outfit.Default != "any" {
		t.Errorf("outfit = %+v", outfit)
	}
	if outfit.OptionLabels["cs"]["evening_gown"] == "" || outfit.Label["cs"] == "" {
		t.Errorf("outfit nemá české názvy: %+v", outfit)
	}
	if p := out.Attributes["piercings"]; p.Type != "multi" || p.Max == 0 {
		t.Errorf("piercings = %+v, čekán typ multi se stropem", p)
	}
	if s := out.Attributes["skin_tone"]; len(s.Range) != 2 {
		t.Errorf("skin_tone nemá rozsah: %+v", s)
	}
	if len(out.Groups) == 0 || out.Groups[0].ID == "" || out.Groups[0].Label["cs"] == "" {
		t.Errorf("skupiny nemají id a název: %+v", out.Groups)
	}
	if out.IdentityGuard.Warn <= 0 {
		t.Error("chybí práh identity_guard")
	}

	// Prompt fragmenty jsou vnitřek serveru; klientovi se neposílají.
	for _, leak := range []string{"floor-length", "mature {sex}", "identity_weight_override", "(buzz cut"} {
		if strings.Contains(body, leak) {
			t.Errorf("odpověď prozrazuje vnitřek tabulky: %q", leak)
		}
	}
}

func TestPresetsEndpointMarksFullBodyPresets(t *testing.T) {
	a := catalogAPI(t)

	var out struct {
		Presets []struct {
			ID            string   `json:"id"`
			Pose          string   `json:"pose"`
			SupportsAttrs []string `json:"supports_attrs"`
			RequiredAttrs []string `json:"required_attrs"`
			Resolution    struct {
				Width  int `json:"width"`
				Height int `json:"height"`
			} `json:"resolution"`
		} `json:"presets"`
	}
	getJSON(t, a.listPresets, &out)

	seen := map[string]bool{}
	for _, p := range out.Presets {
		seen[p.ID] = true
		switch p.ID {
		case "fullbody-studio":
			if p.Pose != "standing" {
				t.Errorf("celotělový preset nehlásí výchozí pózu: %q", p.Pose)
			}
			if p.Resolution.Height <= p.Resolution.Width {
				t.Errorf("celotělový preset není na výšku: %+v", p.Resolution)
			}
			if len(p.RequiredAttrs) != 1 || p.RequiredAttrs[0] != "gender" {
				t.Errorf("celotělový preset nehlásí povinné pohlaví: %v", p.RequiredAttrs)
			}
		case "studio-headshot":
			if p.Pose != "" {
				t.Errorf("portrét hlásí pózu %q", p.Pose)
			}
		}
	}
	// Preset jen pro dávky appka nedostane.
	if seen["rajon-portrait"] {
		t.Error("katalog nabízí skrytý preset rajon-portrait")
	}
	for _, id := range []string{"fullbody-studio", "fullbody-studio-preview", "fullbody-anime", "studio-headshot"} {
		if !seen[id] {
			t.Errorf("preset %s v katalogu chybí", id)
		}
	}
}
