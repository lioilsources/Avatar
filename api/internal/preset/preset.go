package preset

// Preset je recept na jeden vzhled. Struktura odpovídá data/presets/_schema.json —
// když se mění jedno, musí se změnit i druhé (schema se validuje při načtení).
type Preset struct {
	ID            string            `json:"id"`
	Version       int               `json:"version"`
	Category      string            `json:"category"`
	Label         map[string]string `json:"label,omitempty"`
	Checkpoint    string            `json:"checkpoint"`
	Profile       string            `json:"profile"`
	PromptDialect string            `json:"prompt_dialect"`
	LoRAs         []LoRA            `json:"loras,omitempty"`

	PromptTemplate   string `json:"prompt_template"`
	NegativeTemplate string `json:"negative_template,omitempty"`

	Identity   Identity     `json:"identity"`
	ControlNet []ControlNet `json:"controlnet,omitempty"`

	// Pose zapíná celotělovou kompozici podle knihovny póz. Presety
	// portrétů ho nemají — tam kompozici drží depth z fotky.
	Pose *PoseSpec `json:"pose,omitempty"`

	// FaceDetail zapíná druhý průchod, který dorenderuje obličej ve výřezu.
	// U celé postavy má hlava kolem 150 px a bez něj se identita ztratí.
	FaceDetail *FaceDetail `json:"face_detail,omitempty"`

	Sampler    Sampler     `json:"sampler"`
	Resolution *Resolution `json:"resolution,omitempty"`

	SupportsAttrs []string `json:"supports_attrs,omitempty"`
	// RequiredAttrs musí recept zvolit jinak než výchozí hodnotou. U celé
	// postavy pohlaví: bez něj model volí tělo sám a na GPU dal mužskou
	// tvář na ženskou postavu.
	RequiredAttrs    []string `json:"required_attrs,omitempty"`
	NSFWNegativeLock bool     `json:"nsfw_negative_lock"`
	FaceRestore      float64  `json:"face_restore"`
	LicenseTier      string   `json:"license_tier"`
	Thumbnail        string   `json:"thumbnail,omitempty"`

	// Hidden skryje preset z katalogu appky. Slouží dávkám, které ho
	// volají přímo (obsazení pro Rajón, bin/rajon-cast).
	Hidden bool `json:"hidden,omitempty"`

	// effectiveTier je dopočítaný tier po křížové kontrole s licenčním
	// registrem. Není v JSONu presetu — plní ho loader.
	effectiveTier Tier
}

// EffectiveTier vrací tier zjištěný loaderem (ne to, co si preset deklaruje).
func (p *Preset) EffectiveTier() Tier { return p.effectiveTier }

type LoRA struct {
	Name     string  `json:"name"`
	Weight   float64 `json:"weight"`
	Optional bool    `json:"optional,omitempty"`
}

type Identity struct {
	Method string  `json:"method"`
	Weight float64 `json:"weight"`
	Start  float64 `json:"start"`
	End    float64 `json:"end"`
	// HeadMask omezí identitu u portrétu na čtverec hlavy o straně
	// HeadMask × šířka. Celá postava má masku z kostry pózy.
	HeadMask float64 `json:"head_mask,omitempty"`
}

type ControlNet struct {
	Type   string  `json:"type"`
	Weight float64 `json:"weight"`
	Start  float64 `json:"start"`
	End    float64 `json:"end"`
}

// PoseSpec říká, jak silně drží kompozici kostra z data/poses.yaml.
type PoseSpec struct {
	// Default je póza, když ji recept nezvolí atributem `pose`.
	Default string  `json:"default"`
	Weight  float64 `json:"weight"`
	Start   float64 `json:"start"`
	End     float64 `json:"end"`
}

// FaceDetail popisuje druhý průchod nad výřezem hlavy.
type FaceDetail struct {
	// Denoise: kolik z base renderu se ve výřezu přepíše. Nízko = obličej
	// zůstane rozmazaný, vysoko = nesedí na krk a světlo.
	Denoise float64 `json:"denoise"`
	// Steps: 0 = stejně jako sampler presetu.
	Steps int `json:"steps,omitempty"`
	// Size: na kolik se výřez před průchodem zvětší. 0 = 1024.
	Size int `json:"size,omitempty"`
	// IdentityWeight: váha IP-Adapteru ve výřezu. 0 = jako identity.weight.
	// Smí být vyšší než v base — tady už kompozici nerozbije.
	IdentityWeight float64 `json:"identity_weight,omitempty"`
	// PromptTemplate: stejné zástupky jako prompt_template, {attrs} ale
	// nese jen atributy hlavy.
	PromptTemplate string `json:"prompt_template"`
}

// DetailSize vrátí stranu, na kterou se výřez zvětší.
func (f *FaceDetail) DetailSize() int {
	if f.Size > 0 {
		return f.Size
	}
	return 1024
}

type Sampler struct {
	Name      string  `json:"name"`
	Scheduler string  `json:"scheduler"`
	Steps     int     `json:"steps"`
	CFG       float64 `json:"cfg"`
}

type Resolution struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Res vrátí rozlišení presetu, nebo výchozích 1024×1024.
func (p *Preset) Res() Resolution {
	if p.Resolution != nil && p.Resolution.Width > 0 && p.Resolution.Height > 0 {
		return *p.Resolution
	}
	return Resolution{Width: 1024, Height: 1024}
}

// Supports říká, jestli preset umí daný atribut. UI podle toho slidery
// skrývá — viditelný slider, který nic nedělá, je horší než žádný (§9.2).
func (p *Preset) Supports(attr string) bool {
	for _, a := range p.SupportsAttrs {
		if a == attr {
			return true
		}
	}
	return false
}
