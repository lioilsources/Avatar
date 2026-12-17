// Package face drží identitu uživatele — nahrané fotky, odvozená data
// a případnou natrénovanou LoRA.
package face

import "time"

// Version rozlišuje, jak daleko je identita zpracovaná (§4.3 plánu).
type Version int

const (
	// V1 — instant track. Máme výřez obličeje pro IP-Adapter a landmarky.
	// Podobnost střední, dostupné během sekund.
	V1 Version = 1
	// V2 — quality track. Navíc natrénovaná per-user LoRA.
	// Podobnost výrazně lepší, dostupné po pár minutách.
	V2 Version = 2
)

// Face je identita jednoho uživatele.
//
// Recipe referencuje face_id, ne verzi — díky tomu je rerender po dotrénování
// LoRA zadarmo: stejný recept, jiná verze identity, lepší výsledek.
type Face struct {
	ID string `json:"id"`
	// DeviceID je vlastník identity. Cizí zařízení identitu neuvidí.
	DeviceID  string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`

	// Zdrojové fotky po quality gate. Cesty na disk, ne obsah.
	// Mají TTL — jsou to biometrické údaje podle GDPR čl. 9 (§12).
	SourcePhotos []string `json:"source_photos"`

	// Výřez obličeje, který jde do IP-Adapteru přes CLIP image encoder.
	RefCrop string `json:"ref_crop"`

	// Landmarky z MediaPipe. Ve Fázi 0 prázdné — analýza přijde ve Fázi 2.
	Landmarks []Landmark `json:"landmarks,omitempty"`

	// Per-user LoRA. Prázdné, dokud trénink nedoběhne.
	// POZOR: tohle je odvozený biometrický údaj — musí se mazat s účtem (§12).
	LoRAPath    string `json:"lora_path,omitempty"`
	LoRATrigger string `json:"lora_trigger_token,omitempty"`

	// Stav tréninku, aby UI mohlo nenápadně ukázat progress (§9.1).
	TrainState TrainState `json:"train_state"`

	// Traits jsou rysy přečtené ze selfie vision modelem (atribut → volba
	// z atributové tabulky). nil = analýza ještě nedoběhla, prázdná mapa =
	// doběhla, ale nic jistého nenašla. Je to odvozený údaj z fotky —
	// maže se s identitou.
	Traits map[string]string `json:"traits,omitempty"`

	// PhotosPrunedAt je okamžik, kdy retence smazala zdrojové fotky
	// (kromě RefCrop). Nula = fotky jsou ještě všechny.
	PhotosPrunedAt time.Time `json:"-"`
}

// Landmark je jeden bod obličeje v normalizovaných souřadnicích [0,1].
type Landmark struct {
	Index int     `json:"i"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Z     float64 `json:"z"`
}

type TrainState string

const (
	TrainNone    TrainState = "none"    // trénink ještě nezačal
	TrainQueued  TrainState = "queued"  // čeká ve frontě q:train
	TrainRunning TrainState = "running" // běží
	TrainDone    TrainState = "done"    // hotovo, LoRAPath je vyplněná
	TrainFailed  TrainState = "failed"  // selhalo — appka jede dál na instant tracku
)

// Version vrátí, na jaké úrovni identita je.
func (f *Face) Version() Version {
	if f.LoRAPath != "" && f.TrainState == TrainDone {
		return V2
	}
	return V1
}
