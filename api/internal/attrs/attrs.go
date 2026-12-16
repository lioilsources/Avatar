// Package attrs načítá mapovací tabulku atributů (data/attributes.yaml)
// a překládá hodnoty atributů na prompt fragmenty.
//
// Vykonavatele mají dnes vrstvy prompt (text při base renderu) a control
// (póza z knihovny → ControlNet). Vrstvy geometry a mask jsou v tabulce
// popsané, ale jejich vykonavatel (TPS warp, inpaint) přijde ve Fázi 2 —
// do té doby jedou přes prompt a API je hlásí jako degradované.
package attrs

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Layer určuje, jak se atribut technicky vynutí (§2 plánu).
type Layer string

const (
	LayerGeometry Layer = "geometry" // TPS warp vstupní fotky před generací
	LayerMask     Layer = "mask"     // inpaint segmentované oblasti po base renderu
	LayerPrompt   Layer = "prompt"   // textový fragment při base renderu
	LayerControl  Layer = "control"  // volba z knihovny póz → ControlNet hint
)

type Kind string

const (
	KindContinuous Kind = "continuous"
	KindDiscrete   Kind = "discrete"
	KindMulti      Kind = "multi" // víc voleb najednou (piercingy, barevné prameny)
)

// Slot říká, kam se fragment atributu v promptu zařadí.
type Slot string

const (
	SlotAttrs       Slot = ""             // běžný fragment do {attrs}
	SlotSubjectNoun Slot = "subject_noun" // podstatné jméno subjektu (pohlaví)
	SlotSubjectMod  Slot = "subject_mod"  // přívlastek subjektu (věk, původ)
)

// DialectAny je klíč fragmentů společných pro všechny dialekty. Hodí se
// hlavně pro negativy, které bývají v natural i booru stejné.
const DialectAny = "any"

type Attribute struct {
	Layer   Layer             `yaml:"layer"`
	Type    Kind              `yaml:"type"`
	Range   []float64         `yaml:"range"`
	Default any               `yaml:"default"`
	Options []string          `yaml:"options"`
	Max     int               `yaml:"max"` // jen multi: strop počtu voleb, 0 = bez stropu
	Label   map[string]string `yaml:"label"`
	Group   string            `yaml:"group"`

	// OptionLabels jsou názvy voleb pro UI: jazyk → volba → text.
	OptionLabels map[string]map[string]string `yaml:"option_labels"`

	Slot  Slot `yaml:"slot"`
	Order int  `yaml:"order"` // pořadí uvnitř skupiny, při shodě rozhoduje jméno

	// FacePass a Guard přebíjejí výchozí hodnotu skupiny (viz Group).
	FacePass *bool    `yaml:"face_pass"`
	Guard    *float64 `yaml:"guard"`

	// IdentityScale násobí váhu identity, když je atribut změněný. Použije
	// se tam, kde atribut jde přímo proti tváři z fotky (jiný původ).
	// 0 = bez vlivu.
	IdentityScale float64 `yaml:"identity_scale"`

	Geometry *GeometrySpec `yaml:"geometry"`
	Mask     *MaskSpec     `yaml:"mask"`
	Inpaint  *InpaintSpec  `yaml:"inpaint"`

	// Prompt fragmenty podle dialektu: prompt[dialekt][hodnota].
	// U spojitých atributů jsou klíče "-1" a "1", u ostatních názvy voleb.
	// Fragment smí nést váhu v syntaxi ComfyUI: "(buzz cut:1.3)".
	Prompt map[string]map[string]string `yaml:"prompt"`

	// Negative jsou fragmenty do negativního promptu, stejná struktura.
	// Bez nich model u silné změny sklouzne zpět k tomu, co umí nejlíp
	// (dlouhé vlasy, světlá pleť).
	Negative map[string]map[string]string `yaml:"negative"`

	// Compose říká, jak se u typu multi spojí fragmenty vybraných voleb.
	Compose map[string]ComposeSpec `yaml:"compose"`

	// Terms dosazuje hodnoty do zástupek ve fragmentech OSTATNÍCH atributů:
	// volba → zástupka → text. Pohlaví tak určí {person} a {sex}.
	Terms map[string]map[string]string `yaml:"terms"`
}

type ComposeSpec struct {
	Join string `yaml:"join"` // oddělovač položek, výchozí ", "
	Wrap string `yaml:"wrap"` // šablona se zástupkou {items}, výchozí jen položky
}

type GeometrySpec struct {
	Method    string  `yaml:"method"`
	Landmarks []int   `yaml:"landmarks"`
	Scale     float64 `yaml:"scale"`
}

type MaskSpec struct {
	Source       string   `yaml:"source"`
	Regions      []string `yaml:"regions"`
	Subtract     []string `yaml:"subtract"`
	PromptPoints string   `yaml:"prompt_points"`
}

type InpaintSpec struct {
	Denoise                float64 `yaml:"denoise"`
	IdentityWeightOverride float64 `yaml:"identity_weight_override"`
	Feather                int     `yaml:"feather"`
	Expand                 int     `yaml:"expand"`
}

type Group struct {
	ID    string            `yaml:"id" json:"id"`
	Label map[string]string `yaml:"label" json:"label"`

	// FacePass: fragmenty skupiny jdou i do detailního průchodu obličeje.
	// Oblečení tam nepatří — ve výřezu hlavy by si ho model domýšlel.
	FacePass bool `yaml:"face_pass" json:"-"`

	// Guard je váha skupiny v GuardScore. Boty podobnost neohrožují,
	// takže skupiny těla a oblečení mají 0. Nevyplněno = 1.
	Guard *float64 `yaml:"guard" json:"-"`
}

type IdentityGuard struct {
	WarnThreshold float64 `yaml:"warn_threshold" json:"warn_threshold"`
	MaxThreshold  float64 `yaml:"max_threshold" json:"max_threshold"`
}

// SubjectSpec říká, jak se v jednom dialektu skládá {subject}.
type SubjectSpec struct {
	Default string `yaml:"default"` // podstatné jméno, když pohlaví není zvolené
	Join    string `yaml:"join"`
	Article bool   `yaml:"article"` // přirozený jazyk chce člen (a / an)
}

// Table je celá atributová tabulka.
type Table struct {
	Version       int                   `yaml:"version"`
	Attributes    map[string]*Attribute `yaml:"attributes"`
	Groups        []Group               `yaml:"groups"`
	IdentityGuard IdentityGuard         `yaml:"identity_guard"`

	// PromptOrder je pořadí skupin v promptu. Liší se od pořadí tabů v UI:
	// v promptu má větší váhu to, co je dřív, takže subjekt a postava
	// jdou před detaily.
	PromptOrder []string `yaml:"prompt_order"`

	Subject map[string]SubjectSpec `yaml:"subject"`

	// DefaultTerms jsou hodnoty zástupek, když je žádný atribut nenastaví.
	DefaultTerms map[string]string `yaml:"default_terms"`

	// MinIdentityScale je podlaha pro součin IdentityScale — pod ní by
	// z tváře nezbylo nic a výsledek by přestal být avatar uživatele.
	MinIdentityScale float64 `yaml:"min_identity_scale"`
}

// Load načte a zvaliduje attributes.yaml.
func Load(path string) (*Table, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("attributes.yaml: %w", err)
	}
	var t Table
	if err := yaml.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("attributes.yaml parse: %w", err)
	}
	if err := t.validate(); err != nil {
		return nil, err
	}
	return &t, nil
}

// validate chytá chyby, které by se jinak projevily až při renderu jako
// nesmyslný obrázek — tedy nejdráž.
func (t *Table) validate() error {
	known := map[string]bool{}
	for _, g := range t.Groups {
		known[g.ID] = true
	}
	for _, g := range t.PromptOrder {
		if !known[g] {
			return fmt.Errorf("prompt_order: skupina %q není v seznamu groups", g)
		}
	}

	var nouns []string
	for name, a := range t.Attributes {
		switch a.Layer {
		case LayerGeometry, LayerMask, LayerPrompt, LayerControl:
		default:
			return fmt.Errorf("atribut %q: neznámá vrstva %q", name, a.Layer)
		}
		switch a.Type {
		case KindContinuous:
			if len(a.Range) != 2 || a.Range[0] >= a.Range[1] {
				return fmt.Errorf("atribut %q: spojitý atribut potřebuje range [min, max]", name)
			}
		case KindDiscrete:
			if len(a.Options) == 0 {
				return fmt.Errorf("atribut %q: diskrétní atribut potřebuje options", name)
			}
			d, ok := a.Default.(string)
			if !ok || !contains(a.Options, d) {
				return fmt.Errorf("atribut %q: default %v není mezi options", name, a.Default)
			}
		case KindMulti:
			if len(a.Options) == 0 {
				return fmt.Errorf("atribut %q: atribut typu multi potřebuje options", name)
			}
			if a.Max < 0 {
				return fmt.Errorf("atribut %q: max nesmí být záporné", name)
			}
		default:
			return fmt.Errorf("atribut %q: neznámý type %q", name, a.Type)
		}
		if a.Group != "" && !known[a.Group] {
			return fmt.Errorf("atribut %q: group %q není v seznamu groups", name, a.Group)
		}
		if a.Layer == LayerGeometry && a.Geometry == nil {
			return fmt.Errorf("atribut %q: vrstva geometry bez geometry bloku", name)
		}
		if a.Layer == LayerMask && a.Mask == nil {
			return fmt.Errorf("atribut %q: vrstva mask bez mask bloku", name)
		}
		switch a.Slot {
		case SlotAttrs, SlotSubjectMod:
		case SlotSubjectNoun:
			nouns = append(nouns, name)
		default:
			return fmt.Errorf("atribut %q: neznámý slot %q", name, a.Slot)
		}
		if a.IdentityScale < 0 || a.IdentityScale > 1 {
			return fmt.Errorf("atribut %q: identity_scale %v mimo [0, 1]", name, a.IdentityScale)
		}
		if err := a.validateKeys(name); err != nil {
			return err
		}
	}
	if len(nouns) > 1 {
		sort.Strings(nouns)
		return fmt.Errorf("slot subject_noun smí mít jen jeden atribut, mají ho %v", nouns)
	}
	if t.MinIdentityScale < 0 || t.MinIdentityScale > 1 {
		return fmt.Errorf("min_identity_scale %v mimo [0, 1]", t.MinIdentityScale)
	}
	return nil
}

// validateKeys hlídá překlepy: klíč fragmentu, který není mezi options,
// by se tiše nikdy nepoužil a volba by vypadala, že nefunguje.
func (a *Attribute) validateKeys(name string) error {
	valid := func(key string) bool {
		if a.Type == KindContinuous {
			return key == "-1" || key == "1"
		}
		return contains(a.Options, key)
	}
	check := func(block string, m map[string]map[string]string) error {
		for scope, byVal := range m {
			for key := range byVal {
				if !valid(key) {
					return fmt.Errorf("atribut %q: %s.%s má klíč %q, který není platná hodnota", name, block, scope, key)
				}
			}
		}
		return nil
	}
	if err := check("prompt", a.Prompt); err != nil {
		return err
	}
	if err := check("negative", a.Negative); err != nil {
		return err
	}
	if err := check("option_labels", a.OptionLabels); err != nil {
		return err
	}
	for key := range a.Terms {
		if !valid(key) {
			return fmt.Errorf("atribut %q: terms má klíč %q, který není platná hodnota", name, key)
		}
	}
	return nil
}

// Get vrátí atribut podle jména.
func (t *Table) Get(name string) (*Attribute, bool) {
	a, ok := t.Attributes[name]
	return a, ok
}

func (t *Table) group(id string) (Group, bool) {
	for _, g := range t.Groups {
		if g.ID == id {
			return g, true
		}
	}
	return Group{}, false
}

// FacePass říká, jestli fragment atributu patří i do detailního průchodu
// obličeje. Atribut může výchozí hodnotu skupiny přebít.
func (t *Table) FacePass(name string) bool {
	a, ok := t.Attributes[name]
	if !ok {
		return false
	}
	if a.FacePass != nil {
		return *a.FacePass
	}
	g, _ := t.group(a.Group)
	return g.FacePass
}

// GuardWeight je váha atributu v GuardScore.
func (t *Table) GuardWeight(name string) float64 {
	a, ok := t.Attributes[name]
	if !ok {
		return 0
	}
	if a.Guard != nil {
		return *a.Guard
	}
	if g, ok := t.group(a.Group); ok && g.Guard != nil {
		return *g.Guard
	}
	return 1
}

// Vector je sada hodnot atributů zvolená uživatelem.
// Spojité drží float64, diskrétní string, multi seznam řetězců.
type Vector map[string]any

// Validate zkontroluje, že vektor odpovídá tabulce i tomu, co preset umí.
// supported == nil znamená "neomezuj presetem".
func (t *Table) Validate(v Vector, supported map[string]bool) error {
	for name, val := range v {
		a, ok := t.Attributes[name]
		if !ok {
			return fmt.Errorf("neznámý atribut %q", name)
		}
		if supported != nil && !supported[name] {
			return fmt.Errorf("preset nepodporuje atribut %q", name)
		}
		switch a.Type {
		case KindContinuous:
			f, err := toFloat(val)
			if err != nil {
				return fmt.Errorf("atribut %q: očekáváno číslo, přišlo %T", name, val)
			}
			if f < a.Range[0] || f > a.Range[1] {
				return fmt.Errorf("atribut %q: hodnota %v mimo rozsah [%v, %v]", name, f, a.Range[0], a.Range[1])
			}
		case KindDiscrete:
			s, ok := val.(string)
			if !ok {
				return fmt.Errorf("atribut %q: očekáván řetězec, přišlo %T", name, val)
			}
			if !contains(a.Options, s) {
				return fmt.Errorf("atribut %q: %q není mezi %v", name, s, a.Options)
			}
		case KindMulti:
			list, err := toStrings(val)
			if err != nil {
				return fmt.Errorf("atribut %q: očekáván seznam řetězců, přišlo %T", name, val)
			}
			if a.Max > 0 && len(list) > a.Max {
				return fmt.Errorf("atribut %q: nejvýš %d voleb, přišlo %d", name, a.Max, len(list))
			}
			seen := map[string]bool{}
			for _, s := range list {
				if !contains(a.Options, s) {
					return fmt.Errorf("atribut %q: %q není mezi %v", name, s, a.Options)
				}
				if seen[s] {
					return fmt.Errorf("atribut %q: volba %q je tam dvakrát", name, s)
				}
				seen[s] = true
			}
		}
	}
	return nil
}

// GuardScore sečte vážené odchylky od výchozích hodnot. Slouží k varování,
// že uživatel odtlačil vzhled tak daleko, že se ztrácí podobnost (§12).
//
// Váhu určuje skupina: oblečení a šperky mají 0, protože tvář nemění —
// bez toho by varování vyskočilo u každého, kdo si vybere boty a náušnice.
func (t *Table) GuardScore(v Vector) float64 {
	var sum float64
	for name, val := range v {
		a, ok := t.Attributes[name]
		if !ok {
			continue
		}
		w := t.GuardWeight(name)
		if w == 0 {
			continue
		}
		switch a.Type {
		case KindContinuous:
			f, err := toFloat(val)
			if err != nil {
				continue
			}
			d, _ := toFloat(a.Default)
			sum += w * math.Abs(f-d)
		case KindDiscrete:
			// Diskrétní změna se počítá jako jeden celý krok — buď je
			// nastavená jinak než default, nebo ne.
			if s, ok := val.(string); ok {
				if d, ok := a.Default.(string); !ok || s != d {
					sum += w
				}
			}
		case KindMulti:
			if list, err := toStrings(val); err == nil {
				sum += w * float64(len(list))
			}
		}
	}
	return sum
}

// Rendered je vektor atributů přeložený do jednoho dialektu.
type Rendered struct {
	// Subject je fráze pro {subject}: "a 35 year old African woman",
	// v booru "1girl, solo, dark skin, (mature female:1.2)".
	Subject string

	// Positive jsou fragmenty pro {attrs} v pořadí podle prompt_order.
	Positive []string

	// FacePositive je podmnožina Positive pro detailní průchod obličeje.
	FacePositive []string

	// Negative jsou tagy do negativního promptu, bez duplicit.
	Negative []string

	// IdentityScale je násobitel váhy identity, 1 = beze změny.
	IdentityScale float64
}

// Render přeloží vektor na textové fragmenty pro daný dialekt.
//
// Vrstvy geometry a mask sem přispívají taky — prompt je u nich podpůrný
// signál, hlavní vynucení má dělat warp resp. maska. Dokud warp ani masky
// neběží, je prompt jediný mechanismus, takže je to zároveň fallback.
func (t *Table) Render(v Vector, dialect string) Rendered {
	r := Rendered{IdentityScale: 1}
	terms := t.terms(v)

	var noun string
	var mods, neg []string

	for _, name := range t.orderedNames(v) {
		a := t.Attributes[name]
		val := v[name]

		pos := resolveTerms(a.positive(dialect, val), terms)
		if n := resolveTerms(a.negative(dialect, val), terms); n != "" {
			neg = append(neg, n)
		}
		if a.IdentityScale > 0 && a.changed(val) {
			r.IdentityScale *= a.IdentityScale
		}
		if pos == "" {
			continue
		}
		switch a.Slot {
		case SlotSubjectNoun:
			noun = pos
		case SlotSubjectMod:
			mods = append(mods, pos)
		default:
			r.Positive = append(r.Positive, pos)
			if t.FacePass(name) {
				r.FacePositive = append(r.FacePositive, pos)
			}
		}
	}

	r.Subject = t.subject(dialect, noun, mods)
	r.Negative = dedupeTags(neg)
	if r.IdentityScale < t.MinIdentityScale {
		r.IdentityScale = t.MinIdentityScale
	}
	return r
}

// PromptFragments vrátí fragmenty pro {attrs} (bez subjektu).
func (t *Table) PromptFragments(v Vector, dialect string) []string {
	out := t.Render(v, dialect).Positive
	if out == nil {
		return []string{}
	}
	return out
}

// orderedNames vrátí jména atributů z vektoru ve stabilním pořadí:
// skupina podle prompt_order, pak order, pak jméno. Bez stabilního pořadí
// by stejný recept dával jiný prompt, a tím jiný obrázek při stejném seedu.
func (t *Table) orderedNames(v Vector) []string {
	rank := map[string]int{}
	for i, g := range t.PromptOrder {
		rank[g] = i
	}
	for i, g := range t.Groups {
		if _, ok := rank[g.ID]; !ok {
			rank[g.ID] = len(t.PromptOrder) + i
		}
	}

	names := make([]string, 0, len(v))
	for n := range v {
		if _, ok := t.Attributes[n]; ok {
			names = append(names, n)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := t.Attributes[names[i]], t.Attributes[names[j]]
		if ra, rb := rank[a.Group], rank[b.Group]; ra != rb {
			return ra < rb
		}
		if a.Order != b.Order {
			return a.Order < b.Order
		}
		return names[i] < names[j]
	})
	return names
}

// terms posbírá hodnoty zástupek z vybraných voleb.
func (t *Table) terms(v Vector) map[string]string {
	out := map[string]string{}
	for k, val := range t.DefaultTerms {
		out[k] = val
	}
	// Pořadí podle jména, aby při kolizi vždy vyhrál stejný atribut.
	names := make([]string, 0, len(v))
	for n := range v {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		a, ok := t.Attributes[n]
		if !ok || a.Terms == nil {
			continue
		}
		s, ok := v[n].(string)
		if !ok {
			continue
		}
		for k, val := range a.Terms[s] {
			out[k] = val
		}
	}
	return out
}

// subject složí frázi pro {subject}.
func (t *Table) subject(dialect, noun string, mods []string) string {
	spec, ok := t.Subject[dialect]
	if !ok {
		// Tabulka bez bloku subject (nebo neznámý dialekt): chování
		// z doby před atributy postavy.
		spec = SubjectSpec{Default: "person", Join: " ", Article: true}
	}
	if noun == "" {
		noun = spec.Default
	}
	join := spec.Join
	if join == "" {
		join = " "
	}

	var parts []string
	if spec.Article {
		// Přirozený jazyk: přívlastky před podstatným jménem.
		parts = append(parts, mods...)
		parts = append(parts, noun)
	} else {
		// Tagy: počet a pohlaví první, na pořadí tagů záleží.
		parts = append(parts, noun)
		parts = append(parts, mods...)
	}
	s := strings.Join(parts, join)
	if spec.Article && s != "" {
		s = article(s) + " " + s
	}
	return s
}

func article(s string) string {
	switch s[0] {
	case 'a', 'e', 'i', 'o', 'u', 'A', 'E', 'I', 'O', 'U':
		return "an"
	}
	return "a"
}

// Changed říká, jestli hodnota není výchozí (pro povinné atributy presetu).
func (a *Attribute) Changed(val any) bool { return a.changed(val) }

// changed říká, jestli se hodnota liší od výchozí natolik, že se projeví.
func (a *Attribute) changed(val any) bool {
	switch a.Type {
	case KindDiscrete:
		s, ok := val.(string)
		if !ok {
			return false
		}
		d, ok := a.Default.(string)
		return !ok || s != d
	case KindContinuous:
		f, err := toFloat(val)
		if err != nil {
			return false
		}
		d, _ := toFloat(a.Default)
		return math.Abs(f-d) >= continuousThreshold
	case KindMulti:
		list, err := toStrings(val)
		return err == nil && len(list) > 0
	}
	return false
}

// byDialect vrátí fragmenty pro dialekt, jinak společné (any).
func byDialect(m map[string]map[string]string, dialect string) map[string]string {
	if byVal, ok := m[dialect]; ok {
		return byVal
	}
	if dialect == DialectAny {
		return nil
	}
	// Společné fragmenty platí jen pro dialekty, které tabulka zná —
	// neznámý dialekt nesmí tiše dostat text psaný pro jiný model.
	if dialect != "natural" && dialect != "booru" {
		return nil
	}
	return m[DialectAny]
}

func (a *Attribute) positive(dialect string, val any) string {
	return a.fragment(byDialect(a.Prompt, dialect), dialect, val, true)
}

func (a *Attribute) negative(dialect string, val any) string {
	return a.fragment(byDialect(a.Negative, dialect), dialect, val, false)
}

// continuousThreshold: menší odchylky nemá smysl verbalizovat — prompt je
// hrubý nástroj, jemné doladění je práce pro geometry vrstvu.
const continuousThreshold = 0.25

// strongThreshold: od téhle odchylky dostane fragment zesílení.
const strongThreshold = 0.7

// fragment vybere text pro jednu hodnotu. positive rozlišuje pozitivní
// prompt od negativního: zesílení silné odchylky ani skládací šablona
// (compose) v negativu nedávají smysl.
func (a *Attribute) fragment(byVal map[string]string, dialect string, val any, positive bool) string {
	if byVal == nil || !a.changed(val) {
		// Hodnota shodná s defaultem se do promptu nepíše — jinak by se
		// prompt zaplevelil frázemi typu "neutral expression" u obrázku,
		// kde uživatel nic nezměnil.
		return ""
	}
	switch a.Type {
	case KindDiscrete:
		s, _ := val.(string)
		return byVal[s]

	case KindContinuous:
		f, _ := toFloat(val)
		d, _ := toFloat(a.Default)
		delta := f - d
		key := "1"
		if delta < 0 {
			key = "-1"
		}
		frag := byVal[key]
		if frag == "" || !positive || math.Abs(delta) <= strongThreshold {
			return frag
		}
		// Tagové modely slovo "very" neznají, váhu v závorce ano.
		// U přirozeného jazyka je to naopak čitelnější slovem.
		if dialect == "booru" {
			return "(" + frag + ":1.3)"
		}
		return "very " + frag

	case KindMulti:
		selected, _ := toStrings(val)
		// Pořadí podle options, ne podle toho, jak to přišlo z klienta —
		// stejná sada voleb musí dát stejný prompt.
		var items []string
		for _, opt := range a.Options {
			if contains(selected, opt) && byVal[opt] != "" {
				items = append(items, byVal[opt])
			}
		}
		if len(items) == 0 {
			return ""
		}
		if !positive {
			return strings.Join(items, ", ")
		}
		spec, ok := a.Compose[dialect]
		if !ok {
			spec = a.Compose[DialectAny]
		}
		join := spec.Join
		if join == "" {
			join = ", "
		}
		joined := strings.Join(items, join)
		if spec.Wrap == "" {
			return joined
		}
		return strings.ReplaceAll(spec.Wrap, "{items}", joined)
	}
	return ""
}

var termRe = regexp.MustCompile(`\{([a-z_]+)\}`)

// resolveTerms dosadí zástupky ({person}, {sex}) do fragmentu.
//
// Tag, ve kterém zůstane zástupka bez hodnoty, vypadne celý: "mature {sex}"
// bez zvoleného pohlaví nedává smysl a "mature" samotné znamená něco jiného.
func resolveTerms(frag string, terms map[string]string) string {
	if frag == "" || !strings.Contains(frag, "{") {
		return frag
	}
	tags := SplitTags(frag)
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		missing := false
		tag = termRe.ReplaceAllStringFunc(tag, func(m string) string {
			val, ok := terms[m[1:len(m)-1]]
			if !ok || val == "" {
				missing = true
				return ""
			}
			return val
		})
		if !missing {
			out = append(out, tag)
		}
	}
	return strings.Join(out, ", ")
}

// SplitTags rozdělí fragment na tagy podle čárek mimo závorky, takže
// "(wide hips, thick thighs:1.2), curvy" jsou dva tagy, ne tři.
func SplitTags(s string) []string {
	var out []string
	depth, start := 0, 0
	flush := func(end int) {
		if tag := strings.TrimSpace(s[start:end]); tag != "" {
			out = append(out, tag)
		}
	}
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				flush(i)
				start = i + 1
			}
		}
	}
	flush(len(s))
	return out
}

// dedupeTags rozloží fragmenty na tagy a vyhodí opakování. Dva účesy,
// které oba zakazují "long hair", ho do negativu nemají dát dvakrát.
func dedupeTags(frags []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range frags {
		for _, tag := range SplitTags(f) {
			key := strings.ToLower(tag)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, tag)
		}
	}
	return out
}

func toFloat(v any) (float64, error) {
	switch n := v.(type) {
	case float64:
		return n, nil
	case float32:
		return float64(n), nil
	case int:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case json.Number:
		return n.Float64()
	case string:
		return strconv.ParseFloat(n, 64)
	default:
		return 0, fmt.Errorf("nelze převést %T na číslo", v)
	}
}

// toStrings převede hodnotu atributu typu multi na seznam řetězců.
// Z JSONu přijde []any, z testů a kódu []string.
func toStrings(v any) ([]string, error) {
	switch list := v.(type) {
	case []string:
		return list, nil
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("položka %v není řetězec", item)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("nelze převést %T na seznam", v)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Join spojí fragmenty do jednoho promptového bloku.
func Join(frags []string) string {
	return strings.Join(frags, ", ")
}
