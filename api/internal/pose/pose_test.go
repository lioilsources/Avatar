package pose

import (
	"bytes"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func library(t *testing.T) *Library {
	t.Helper()
	// Skutečný datový soubor, ne fixtura — testy tím hlídají i data.
	lib, err := Load(filepath.Join("..", "..", "..", "data", "poses.yaml"))
	if err != nil {
		t.Fatalf("poses.yaml se nenačetl: %v", err)
	}
	return lib
}

// resolutions jsou rozlišení, na kterých presety pózy používají.
var resolutions = [][2]int{{832, 1216}, {704, 1024}, {1024, 1024}}

func TestRealLibraryLoads(t *testing.T) {
	lib := library(t)
	if len(lib.IDs()) == 0 {
		t.Fatal("prázdná knihovna póz")
	}
	for _, id := range lib.IDs() {
		p, _ := lib.Get(id)
		if p.ID != id {
			t.Errorf("póza %q má ID %q", id, p.ID)
		}
		if p.Label["cs"] == "" {
			t.Errorf("póza %q nemá český název", id)
		}
		// Popis pózy drží text a kostru ve shodě; bez něj prompt
		// o póze mlčí a model si ji vykládá po svém.
		for _, dialect := range []string{"natural", "booru"} {
			if p.Prompt[dialect] == "" {
				t.Errorf("póza %q nemá popis v dialektu %s", id, dialect)
			}
		}
	}
}

func TestFaceBoxFitsImageAndLatentGrid(t *testing.T) {
	lib := library(t)
	for _, id := range lib.IDs() {
		p, _ := lib.Get(id)
		for _, r := range resolutions {
			w, h := r[0], r[1]
			b := p.FaceBox(w, h)

			if b.X%8 != 0 || b.Y%8 != 0 || b.Size%8 != 0 {
				t.Errorf("%s %dx%d: výřez %+v nesedí na mřížku latentu", id, w, h, b)
			}
			if b.X < 0 || b.Y < 0 || b.X+b.Size > w || b.Y+b.Size > h {
				t.Errorf("%s %dx%d: výřez %+v přesahuje obrázek", id, w, h, b)
			}
			if b.Size < 64 {
				t.Errorf("%s %dx%d: výřez %+v je moc malý", id, w, h, b)
			}
		}
	}
}

// TestFaceBoxContainsHead: výřez musí obsahovat všechny body hlavy
// s rezervou, jinak by detailní průchod přerenderoval jen kus obličeje.
func TestFaceBoxContainsHead(t *testing.T) {
	lib := library(t)
	for _, id := range lib.IDs() {
		p, _ := lib.Get(id)
		for _, r := range resolutions {
			w, h := r[0], r[1]
			b := p.FaceBox(w, h)
			sx, sy := float64(w)/p.canvasW, float64(h)/p.canvasH
			margin := float64(b.Size) * 0.1

			for _, name := range []string{"nose", "r_eye", "l_eye", "r_ear", "l_ear"} {
				pt, ok := p.Keypoints[name]
				if !ok {
					continue
				}
				x, y := pt[0]*sx, pt[1]*sy
				if x < float64(b.X)+margin || x > float64(b.X+b.Size)-margin ||
					y < float64(b.Y) || y > float64(b.Y+b.Size)-margin {
					t.Errorf("%s %dx%d: bod %s (%.0f, %.0f) není uvnitř výřezu %+v s rezervou", id, w, h, name, x, y, b)
				}
			}
		}
	}
}

func TestFaceBoxScalesWithResolution(t *testing.T) {
	lib := library(t)
	p, ok := lib.Get("standing")
	if !ok {
		t.Fatal("póza standing chybí")
	}
	big, small := p.FaceBox(832, 1216), p.FaceBox(416, 608)
	if small.Size*2 < big.Size-16 || small.Size*2 > big.Size+16 {
		t.Errorf("výřez se neškáluje s rozlišením: %+v vs %+v", big, small)
	}
}

func TestRenderDrawsOpenPoseColors(t *testing.T) {
	lib := library(t)
	p, _ := lib.Get("standing")
	img := p.Render(832, 1216)

	if got := img.Bounds().Size(); got.X != 832 || got.Y != 1216 {
		t.Fatalf("rozměr = %v", got)
	}
	// Pozadí černé a neprůhledné — průhledné by ComfyUI načetlo s alfou.
	if c := img.RGBAAt(2, 2); c != (color.RGBA{0, 0, 0, 255}) {
		t.Errorf("roh = %v, čekána neprůhledná černá", c)
	}
	// Klouby v plné barvě palety: nos je první, tedy červený.
	nose := p.Keypoints["nose"]
	if c := img.RGBAAt(int(nose[0]), int(nose[1])); c != palette[0] {
		t.Errorf("nos = %v, čekáno %v", c, palette[0])
	}
	// Spojnice krk–nos (13. v pořadí, modrá) je ztlumená na 60 %.
	neck := p.Keypoints["neck"]
	mid := img.RGBAAt(int((nose[0]+neck[0])/2), int((nose[1]+neck[1])/2))
	if mid != (color.RGBA{0, 0, 153, 255}) {
		t.Errorf("střed spojnice krk–nos = %v, čekána ztlumená modrá", mid)
	}
}

func TestMissingKeypointIsNotDrawn(t *testing.T) {
	lib := library(t)
	p, ok := lib.Get("three_quarter")
	if !ok {
		t.Fatal("póza three_quarter chybí")
	}
	if _, has := p.Keypoints["r_ankle"]; has {
		t.Fatal("test počítá s tím, že póza po kolena nemá kotníky")
	}
	// Bez kotníku nesmí vzniknout holeň z kolene do rohu obrázku.
	img := p.Render(832, 1216)
	if c := img.RGBAAt(4, 4); c != (color.RGBA{0, 0, 0, 255}) {
		t.Errorf("v rohu je %v — chybějící bod se nakreslil na nule", c)
	}
}

func TestStrokeRatioGrowsWithResolution(t *testing.T) {
	cases := []struct {
		w, h int
		want float64
	}{
		{384, 480, 1}, {704, 1024, 3}, {768, 768, 2}, {832, 1216, 3}, {2048, 2048, 4},
	}
	for _, c := range cases {
		if got := strokeRatio(c.w, c.h); got != c.want {
			t.Errorf("strokeRatio(%d, %d) = %v, čekáno %v", c.w, c.h, got, c.want)
		}
	}
}

func TestPNGDecodes(t *testing.T) {
	lib := library(t)
	p, _ := lib.Get("walking")
	data, err := p.PNG(704, 1024)
	if err != nil {
		t.Fatalf("PNG: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("PNG nejde dekódovat: %v", err)
	}
	if s := img.Bounds().Size(); s.X != 704 || s.Y != 1024 {
		t.Errorf("rozměr PNG = %v", s)
	}
}

func TestLoadRejectsBrokenLibrary(t *testing.T) {
	cases := map[string]string{
		"neznámý bod": `
version: 1
canvas: [100, 100]
poses:
  x:
    keypoints: { nose: [50, 10], neck: [50, 30], tail: [1, 1] }
`,
		"chybí nos": `
version: 1
canvas: [100, 100]
poses:
  x:
    keypoints: { neck: [50, 30] }
`,
		"bod mimo plátno": `
version: 1
canvas: [100, 100]
poses:
  x:
    keypoints: { nose: [50, 10], neck: [50, 130] }
`,
		"chybí plátno": `
version: 1
poses:
  x:
    keypoints: { nose: [50, 10], neck: [50, 30] }
`,
		"žádná póza": `
version: 1
canvas: [100, 100]
`,
	}
	for name, body := range cases {
		path := filepath.Join(t.TempDir(), "poses.yaml")
		if err := os.WriteFile(path, []byte(strings.TrimLeft(body, "\n")), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Errorf("%s: rozbitá knihovna se načetla", name)
		}
	}
}
