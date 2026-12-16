// Package pose drží knihovnu póz (data/poses.yaml) a kreslí z ní hint
// pro openpose ControlNet.
//
// Pevná kostra dělá dvě věci najednou: určuje kompozici celé postavy
// a říká předem, kde bude hlava. To druhé je důvod, proč tu knihovna je —
// identitu jde omezit na oblast hlavy a obličej dorenderovat ve výřezu
// bez detektoru obličejů, který by licenčně neprošel.
package pose

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"sort"

	"gopkg.in/yaml.v3"
)

// Point je bod kostry v pixelech plátna knihovny.
type Point [2]float64

// keypointOrder je pořadí 18 bodů COCO, jak ho kreslí OpenPose.
var keypointOrder = []string{
	"nose", "neck",
	"r_shoulder", "r_elbow", "r_wrist",
	"l_shoulder", "l_elbow", "l_wrist",
	"r_hip", "r_knee", "r_ankle",
	"l_hip", "l_knee", "l_ankle",
	"r_eye", "l_eye", "r_ear", "l_ear",
}

// limbs jsou spojnice bodů (indexy do keypointOrder) ve stejném pořadí,
// v jakém je kreslí controlnet_aux — barva se bere podle pořadí.
var limbs = [][2]int{
	{1, 2}, {1, 5}, {2, 3}, {3, 4}, {5, 6}, {6, 7},
	{1, 8}, {8, 9}, {9, 10}, {1, 11}, {11, 12}, {12, 13},
	{1, 0}, {0, 14}, {14, 16}, {0, 15}, {15, 17},
}

// palette jsou barvy OpenPose. ControlNet je na ně natrénovaný — jiné
// barvy znamenají jinou (nebo žádnou) pózu.
var palette = []color.RGBA{
	{255, 0, 0, 255}, {255, 85, 0, 255}, {255, 170, 0, 255}, {255, 255, 0, 255},
	{170, 255, 0, 255}, {85, 255, 0, 255}, {0, 255, 0, 255}, {0, 255, 85, 255},
	{0, 255, 170, 255}, {0, 255, 255, 255}, {0, 170, 255, 255}, {0, 85, 255, 255},
	{0, 0, 255, 255}, {85, 0, 255, 255}, {170, 0, 255, 255}, {255, 0, 255, 255},
	{255, 0, 170, 255}, {255, 0, 85, 255},
}

// Pose je jedna póza z knihovny.
type Pose struct {
	ID        string            `yaml:"-"`
	Label     map[string]string `yaml:"label"`
	Prompt    map[string]string `yaml:"prompt"` // dialekt → popis pózy
	Keypoints map[string]Point  `yaml:"keypoints"`

	canvasW, canvasH float64
}

// Library je obsah data/poses.yaml.
type Library struct {
	Version int              `yaml:"version"`
	Canvas  [2]float64       `yaml:"canvas"`
	Poses   map[string]*Pose `yaml:"poses"`
}

// Load načte a zvaliduje knihovnu póz.
func Load(path string) (*Library, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("poses.yaml: %w", err)
	}
	var lib Library
	if err := yaml.Unmarshal(raw, &lib); err != nil {
		return nil, fmt.Errorf("poses.yaml parse: %w", err)
	}
	if lib.Canvas[0] <= 0 || lib.Canvas[1] <= 0 {
		return nil, fmt.Errorf("poses.yaml: chybí canvas [šířka, výška]")
	}
	if len(lib.Poses) == 0 {
		return nil, fmt.Errorf("poses.yaml: žádná póza")
	}

	known := map[string]bool{}
	for _, k := range keypointOrder {
		known[k] = true
	}
	for id, p := range lib.Poses {
		p.ID = id
		p.canvasW, p.canvasH = lib.Canvas[0], lib.Canvas[1]

		for name, pt := range p.Keypoints {
			if !known[name] {
				return nil, fmt.Errorf("póza %q: neznámý bod %q", id, name)
			}
			if pt[0] < 0 || pt[0] > p.canvasW || pt[1] < 0 || pt[1] > p.canvasH {
				return nil, fmt.Errorf("póza %q: bod %q %v je mimo plátno", id, name, pt)
			}
		}
		// Nos a krk určují výřez hlavy; bez nich nejde dorenderovat obličej.
		for _, need := range []string{"nose", "neck"} {
			if _, ok := p.Keypoints[need]; !ok {
				return nil, fmt.Errorf("póza %q: chybí bod %q", id, need)
			}
		}
		if p.headUnit() < 1 {
			return nil, fmt.Errorf("póza %q: nos a krk jsou na stejném místě", id)
		}
	}
	return &lib, nil
}

// Get vrátí pózu podle id.
func (l *Library) Get(id string) (*Pose, bool) {
	p, ok := l.Poses[id]
	return p, ok
}

// IDs vrátí seřazená id póz.
func (l *Library) IDs() []string {
	out := make([]string, 0, len(l.Poses))
	for id := range l.Poses {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// headUnit je vzdálenost nos–krk v pixelech plátna. Slouží jako měřítko
// hlavy: je v kostře vždy a s otočením hlavy se mění málo.
func (p *Pose) headUnit() float64 {
	n, k := p.Keypoints["nose"], p.Keypoints["neck"]
	return math.Hypot(n[0]-k[0], n[1]-k[1])
}

// Box je čtvercový výřez v pixelech výstupního obrázku.
type Box struct {
	X, Y, Size int
}

// faceBoxScale: strana výřezu v násobcích vzdálenosti nos–krk. Hlava je
// zhruba 1,4 té vzdálenosti, takže 2,6 dává necelé dvě výšky hlavy —
// vejdou se vlasy i krk a zbude okraj na prolnutí.
const faceBoxScale = 2.6

// faceBoxLift posouvá střed výřezu nad nos (v násobcích nos–krk);
// střed hlavy je u očí, ne u nosu.
const faceBoxLift = 0.15

// FaceBox vrátí výřez hlavy pro obrázek w×h.
//
// Strana i poloha jsou násobky 8, aby výřez seděl na mřížku latentu,
// a výřez se vždy vejde do obrázku.
func (p *Pose) FaceBox(w, h int) Box {
	sx, sy := float64(w)/p.canvasW, float64(h)/p.canvasH
	n, k := p.Keypoints["nose"], p.Keypoints["neck"]
	unit := math.Hypot((n[0]-k[0])*sx, (n[1]-k[1])*sy)

	size := round8(faceBoxScale * unit)
	if limit := floor8(min(w, h)); size > limit {
		size = limit
	}
	if size < 64 {
		size = 64
	}

	cx := n[0] * sx
	cy := n[1]*sy - faceBoxLift*unit

	x := clamp(round8(cx-float64(size)/2), 0, floor8(w-size))
	y := clamp(round8(cy-float64(size)/2), 0, floor8(h-size))
	return Box{X: x, Y: y, Size: size}
}

func round8(v float64) int { return int(math.Round(v/8)) * 8 }
func floor8(v int) int     { return v / 8 * 8 }

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// strokeRatio je násobitel tloušťky čar podle velikosti obrázku. Stejné
// prahy používá xinsir u openpose ControlNetu pro SDXL: na 1024 px by
// čára o původních 4 px byla pro model skoro neviditelná.
func strokeRatio(w, h int) float64 {
	switch m := max(w, h); {
	case m < 500:
		return 1
	case m < 1000:
		return 2
	case m < 2000:
		return 3
	default:
		return 4
	}
}

// Render nakreslí kostru na černé pozadí v rozlišení w×h.
func (p *Pose) Render(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255 // neprůhledná černá
	}

	sx, sy := float64(w)/p.canvasW, float64(h)/p.canvasH
	stroke := 4 * strokeRatio(w, h)

	pts := make([]*[2]float64, len(keypointOrder))
	for i, name := range keypointOrder {
		if pt, ok := p.Keypoints[name]; ok {
			pts[i] = &[2]float64{pt[0] * sx, pt[1] * sy}
		}
	}

	// Spojnice jsou ztlumené na 60 %, klouby v plné barvě — tak to kreslí
	// controlnet_aux a tak to model viděl při tréninku.
	for i, l := range limbs {
		a, b := pts[l[0]], pts[l[1]]
		if a == nil || b == nil {
			continue
		}
		c := palette[i]
		dim := color.RGBA{uint8(float64(c.R) * 0.6), uint8(float64(c.G) * 0.6), uint8(float64(c.B) * 0.6), 255}
		fillEllipse(img, a[0], a[1], b[0], b[1], stroke, dim)
	}
	for i, pt := range pts {
		if pt == nil {
			continue
		}
		fillCircle(img, pt[0], pt[1], stroke, palette[i])
	}
	return img
}

// PNG vrátí kostru jako PNG připravené k nahrání do ComfyUI.
func (p *Pose) PNG(w, h int) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, p.Render(w, h)); err != nil {
		return nil, fmt.Errorf("póza %q: png: %w", p.ID, err)
	}
	return buf.Bytes(), nil
}

// fillEllipse vyplní elipsu, jejíž hlavní osa je úsečka a–b a vedlejší
// poloosa je half. Tak OpenPose kreslí končetiny.
func fillEllipse(img *image.RGBA, ax, ay, bx, by, half float64, c color.RGBA) {
	cx, cy := (ax+bx)/2, (ay+by)/2
	major := math.Hypot(bx-ax, by-ay) / 2
	if major < 0.5 {
		return
	}
	angle := math.Atan2(by-ay, bx-ax)
	cos, sin := math.Cos(angle), math.Sin(angle)

	reach := math.Max(major, half)
	b := img.Bounds()
	x0, x1 := clamp(int(cx-reach)-1, b.Min.X, b.Max.X-1), clamp(int(cx+reach)+1, b.Min.X, b.Max.X-1)
	y0, y1 := clamp(int(cy-reach)-1, b.Min.Y, b.Max.Y-1), clamp(int(cy+reach)+1, b.Min.Y, b.Max.Y-1)

	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			dx, dy := float64(x)-cx, float64(y)-cy
			u := (dx*cos + dy*sin) / major
			v := (-dx*sin + dy*cos) / half
			if u*u+v*v <= 1 {
				img.SetRGBA(x, y, c)
			}
		}
	}
}

func fillCircle(img *image.RGBA, cx, cy, r float64, c color.RGBA) {
	b := img.Bounds()
	x0, x1 := clamp(int(cx-r)-1, b.Min.X, b.Max.X-1), clamp(int(cx+r)+1, b.Min.X, b.Max.X-1)
	y0, y1 := clamp(int(cy-r)-1, b.Min.Y, b.Max.Y-1), clamp(int(cy+r)+1, b.Min.Y, b.Max.Y-1)
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			dx, dy := float64(x)-cx, float64(y)-cy
			if dx*dx+dy*dy <= r*r {
				img.SetRGBA(x, y, c)
			}
		}
	}
}
