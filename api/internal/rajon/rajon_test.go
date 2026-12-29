package rajon

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ol1n/avatar/api/internal/attrs"
	"github.com/ol1n/avatar/api/internal/preset"
)

const dataDir = "../../../data"

func loadSpec(t *testing.T) *Spec {
	t.Helper()
	s, err := LoadSpec(filepath.Join(dataDir, "rajon.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func loadTable(t *testing.T) *attrs.Table {
	t.Helper()
	tb, err := attrs.Load(filepath.Join(dataDir, "attributes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func portrait(size int) image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.SetNRGBA(x, y, color.NRGBA{0x1E, 0x1F, 0x24, 0xFF})
		}
	}
	return img
}

// Přejmenování klíče nebo volby v attributes.yaml musí shodit test tady,
// ne až import v Rajónu.
func TestSpecMatchesAttributeTable(t *testing.T) {
	if err := loadSpec(t).Validate(loadTable(t)); err != nil {
		t.Fatal(err)
	}
}

func TestSpecRejectsUnknownOption(t *testing.T) {
	s := &Spec{Version: 2, Attributes: map[string][]string{"hair_color": {"black", "chartreuse"}}}
	if err := s.Validate(loadTable(t)); err == nil {
		t.Fatal("neznámá volba prošla")
	}
}

func TestPackCarriesOnlyGameAttributes(t *testing.T) {
	s := loadSpec(t)
	in := map[string]any{
		"gender":        "man",
		"hair_color":    "original", // nech podle fotky: nevyváží se
		"beard":         "stubble",
		"lips_fullness": "full", // hra ho nečte
		"face_id":       "f-123",
		"seed":          42,
	}
	var buf bytes.Buffer
	if err := Pack(&buf, s, "Jirka", in, portrait(1024)); err != nil {
		t.Fatal(err)
	}

	m, img, err := Read(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"gender": "man", "beard": "stubble"}
	if len(m.Attrs) != len(want) {
		t.Fatalf("attrs %v, čekal jsem %v", m.Attrs, want)
	}
	for k, v := range want {
		if m.Attrs[k] != v {
			t.Errorf("attrs[%s] = %q, čekal jsem %q", k, m.Attrs[k], v)
		}
	}
	if m.Format != Format || m.AttrsVersion != s.Version || m.Name != "Jirka" || m.Portrait != "portrait.png" {
		t.Errorf("manifest %+v", m)
	}
	if b := img.Bounds(); b.Dx() != PortraitSize || b.Dy() != PortraitSize {
		t.Errorf("portrét %v, čekal jsem %d px", b, PortraitSize)
	}
}

// Balíček nesmí jít spárovat s identitou na serveru.
func TestPackHasNoIdentifiers(t *testing.T) {
	var buf bytes.Buffer
	in := map[string]any{"gender": "woman", "face_id": "f-123", "lora": "x.safetensors"}
	if err := Pack(&buf, loadSpec(t), "Bára", in, portrait(64)); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, f := range zr.File {
		names = append(names, f.Name)
		if f.Name != "rajon.json" {
			continue
		}
		rc, _ := f.Open()
		var raw map[string]any
		if err := json.NewDecoder(rc).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		rc.Close()
		for k := range raw {
			switch k {
			case "format", "attrs_version", "name", "attrs", "portrait":
			default:
				t.Errorf("rajon.json má pole navíc: %s", k)
			}
		}
		js, _ := json.Marshal(raw)
		for _, bad := range []string{"face_id", "f-123", "lora", "seed", "device"} {
			if strings.Contains(string(js), bad) {
				t.Errorf("rajon.json obsahuje %q: %s", bad, js)
			}
		}
	}
	if strings.Join(names, ",") != "rajon.json,portrait.png" {
		t.Errorf("soubory v balíčku: %v", names)
	}
}

func TestReadRejectsExtraFields(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("rajon.json")
	w.Write([]byte(`{"format":1,"attrs_version":2,"name":"x","attrs":{},"portrait":"portrait.png","face_id":"f"}`))
	zw.Close()
	if _, _, err := Read(buf.Bytes()); err == nil {
		t.Fatal("balíček s face_id prošel")
	}
}

// Obsazení pro Rajón: 24 receptů, dospělí, jen atributy ze seznamu hry
// a z presetu, žádná skutečná tvář.
func TestCastIsValid(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(dataDir, "rajon-cast.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var cast struct {
		Preset string `yaml:"preset"`
		Cast   []struct {
			Name  string         `yaml:"name"`
			Seed  int64          `yaml:"seed"`
			Attrs map[string]any `yaml:"attrs"`
		} `yaml:"cast"`
	}
	if err := yaml.Unmarshal(b, &cast); err != nil {
		t.Fatal(err)
	}
	if len(cast.Cast) != 24 {
		t.Errorf("obsazení má %d receptů, čekám 24", len(cast.Cast))
	}

	ps, err := preset.NewStore(filepath.Join(dataDir, "presets"), filepath.Join(dataDir, "licenses.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	p, ok := ps.Get(cast.Preset)
	if !ok {
		t.Fatalf("preset %q neexistuje", cast.Preset)
	}
	if p.Identity.Method != "none" || !p.Hidden || !p.NSFWNegativeLock || !ps.Allowed(p) {
		t.Errorf("preset %s: identity %q, hidden %v, nsfw lock %v, povolený %v",
			p.ID, p.Identity.Method, p.Hidden, p.NSFWNegativeLock, ps.Allowed(p))
	}
	supported := map[string]bool{}
	for _, a := range p.SupportsAttrs {
		supported[a] = true
	}

	s, tb := loadSpec(t), loadTable(t)
	names, seeds := map[string]bool{}, map[int64]bool{}
	for _, c := range cast.Cast {
		if c.Name == "" || names[c.Name] {
			t.Errorf("prázdné nebo zdvojené jméno %q", c.Name)
		}
		names[c.Name] = true
		if seeds[c.Seed] {
			t.Errorf("%s: zdvojený seed %d", c.Name, c.Seed)
		}
		seeds[c.Seed] = true
		if err := tb.Validate(attrs.Vector(c.Attrs), supported); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
		if age, _ := c.Attrs["age"].(string); age == "" || age == "unspecified" {
			t.Errorf("%s: chybí věk (jen dospělí, 20–60+)", c.Name)
		}
		for k := range c.Attrs {
			if _, game := s.Attributes[k]; !game && k != "age" && k != "mood" {
				t.Errorf("%s: atribut %q hra nečte", c.Name, k)
			}
		}
	}
}
