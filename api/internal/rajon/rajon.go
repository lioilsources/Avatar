// Package rajon skládá herní balíčky pro hru Rajón (Prompts/rajon-balicek.md).
//
// Balíček <jméno>.rajon je zip s receptem rajon.json a portrétem portrait.png
// (512 × 512). Nese jen atributy ze seznamu data/rajon.yaml — nikdy face_id,
// LoRA, seed, hashe modelů ani id zařízení, aby nešel spárovat s identitou
// na serveru.
package rajon

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/ol1n/avatar/api/internal/attrs"
)

// Format je verze obálky balíčku (rajon.json → format).
const Format = 1

// PortraitSize je strana portrétu v balíčku.
const PortraitSize = 512

const (
	manifestName = "rajon.json"
	portraitName = "portrait.png"
)

// Spec je seznam atributů, které hra čte (data/rajon.yaml).
type Spec struct {
	Version    int                 `yaml:"version"`
	Attributes map[string][]string `yaml:"attributes"`
}

// LoadSpec načte data/rajon.yaml.
func LoadSpec(path string) (*Spec, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("čtení %s: %w", path, err)
	}
	var s Spec
	if err := yaml.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("parsování %s: %w", path, err)
	}
	if s.Version < 1 || len(s.Attributes) == 0 {
		return nil, fmt.Errorf("%s: chybí version nebo attributes", path)
	}
	return &s, nil
}

// Validate ověří, že každý klíč a každá volba seznamu existuje v tabulce
// atributů. Bez toho by se přejmenování v attributes.yaml ukázalo až v Rajónu.
func (s *Spec) Validate(t *attrs.Table) error {
	for _, name := range s.names() {
		a, ok := t.Get(name)
		if !ok {
			return fmt.Errorf("rajon.yaml: atribut %q není v attributes.yaml", name)
		}
		if a.Type != attrs.KindDiscrete {
			return fmt.Errorf("rajon.yaml: atribut %q není diskrétní", name)
		}
		opts := s.Attributes[name]
		if len(opts) == 0 {
			return fmt.Errorf("rajon.yaml: atribut %q nemá volby", name)
		}
		for _, o := range opts {
			if !contains(a.Options, o) {
				return fmt.Errorf("rajon.yaml: %s=%q není v attributes.yaml", name, o)
			}
		}
	}
	return nil
}

// Filter nechá jen atributy a volby, které hra zná. `original` a další
// hodnoty mimo seznam vypadnou — Rajón pak použije svou výchozí.
func (s *Spec) Filter(v map[string]any) map[string]string {
	out := map[string]string{}
	for name, val := range v {
		opts, ok := s.Attributes[name]
		if !ok {
			continue
		}
		str, ok := val.(string)
		if !ok || !contains(opts, str) {
			continue
		}
		out[name] = str
	}
	return out
}

func (s *Spec) names() []string {
	out := make([]string, 0, len(s.Attributes))
	for k := range s.Attributes {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Manifest je rajon.json. Pole jsou úplný výčet: nic dalšího do balíčku nesmí.
type Manifest struct {
	Format       int               `json:"format"`
	AttrsVersion int               `json:"attrs_version"`
	Name         string            `json:"name"`
	Attrs        map[string]string `json:"attrs"`
	Portrait     string            `json:"portrait"`
}

// Pack zapíše balíček. attrs se profiltrují přes spec, portrét se zmenší
// na 512 × 512.
func Pack(w io.Writer, s *Spec, name string, v map[string]any, portrait image.Image) error {
	if name == "" {
		return fmt.Errorf("balíček bez jména")
	}
	m := Manifest{
		Format:       Format,
		AttrsVersion: s.Version,
		Name:         name,
		Attrs:        s.Filter(v),
		Portrait:     portraitName,
	}
	mj, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("rajon.json: %w", err)
	}
	var pb bytes.Buffer
	if err := png.Encode(&pb, Downscale(portrait, PortraitSize)); err != nil {
		return fmt.Errorf("portrait.png: %w", err)
	}

	zw := zip.NewWriter(w)
	for _, f := range []struct {
		name string
		data []byte
	}{{manifestName, append(mj, '\n')}, {portraitName, pb.Bytes()}} {
		// Bez časové značky: stejný vstup = stejný balíček.
		fw, err := zw.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Deflate})
		if err != nil {
			return fmt.Errorf("zip %s: %w", f.name, err)
		}
		if _, err := fw.Write(f.data); err != nil {
			return fmt.Errorf("zip %s: %w", f.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("zip: %w", err)
	}
	return nil
}

// Read přečte balíček zpět (testy a kontrola výstupu dávky).
func Read(b []byte) (*Manifest, image.Image, error) {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, nil, fmt.Errorf("zip: %w", err)
	}
	var m *Manifest
	var img image.Image
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return nil, nil, fmt.Errorf("zip %s: %w", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("zip %s: %w", f.Name, err)
		}
		switch f.Name {
		case manifestName:
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.DisallowUnknownFields()
			m = &Manifest{}
			if err := dec.Decode(m); err != nil {
				return nil, nil, fmt.Errorf("rajon.json: %w", err)
			}
		case portraitName:
			if img, err = png.Decode(bytes.NewReader(data)); err != nil {
				return nil, nil, fmt.Errorf("portrait.png: %w", err)
			}
		default:
			return nil, nil, fmt.Errorf("neočekávaný soubor %q v balíčku", f.Name)
		}
	}
	if m == nil || img == nil {
		return nil, nil, fmt.Errorf("balíček nemá rajon.json nebo portrait.png")
	}
	return m, img, nil
}

// Downscale zmenší čtvercový obrázek na size × size průměrováním pixelů
// (box filtr). Stačí na zmenšení 1024 → 512 bez další závislosti.
func Downscale(src image.Image, size int) image.Image {
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		y0 := b.Min.Y + y*b.Dy()/size
		y1 := max(b.Min.Y+(y+1)*b.Dy()/size, y0+1)
		for x := 0; x < size; x++ {
			x0 := b.Min.X + x*b.Dx()/size
			x1 := max(b.Min.X+(x+1)*b.Dx()/size, x0+1)
			var r, g, bl, a, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					c := color.NRGBAModel.Convert(src.At(sx, sy)).(color.NRGBA)
					r += uint64(c.R)
					g += uint64(c.G)
					bl += uint64(c.B)
					a += uint64(c.A)
					n++
				}
			}
			dst.SetNRGBA(x, y, color.NRGBA{uint8(r / n), uint8(g / n), uint8(bl / n), uint8(a / n)})
		}
	}
	return dst
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
