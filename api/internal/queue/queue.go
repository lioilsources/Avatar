// Package queue jsou drátové typy mezi API a workerem (/worker/v1).
// Sdílí je obě strany, aby se formát nerozjel.
package queue

import "github.com/ol1n/avatar/api/internal/comfy"

// WorkerHeader nese jméno workeru. Hlášení k jobu musí přijít od toho,
// kdo si ho vzal.
const WorkerHeader = "X-Avatar-Worker"

// Typy jobů.
const (
	TypeRender  = "render"
	TypeTrain   = "train"
	TypeDelete  = "delete"
	TypeAnalyze = "analyze"
)

// Stats je stav fronty: počty čekajících a běžících jobů podle typu.
type Stats struct {
	Queued  map[string]int `json:"queued"`
	Running map[string]int `json:"running"`
}

// ClaimRequest žádá o job jednoho z typů.
type ClaimRequest struct {
	Types []string `json:"types"`
}

// Claim je přidělený job se vším, co worker potřebuje.
type Claim struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	FaceID   string       `json:"face_id,omitempty"`
	Attempts int          `json:"attempts"`
	Render   *RenderSpec  `json:"render,omitempty"`
	Train    *TrainSpec   `json:"train,omitempty"`
	Delete   *DeleteSpec  `json:"delete,omitempty"`
	Analyze  *AnalyzeSpec `json:"analyze,omitempty"`
}

// Input je soubor, který worker stáhne z API (Path je relativní k API)
// a nahraje do ComfyUI pod jménem Name.
type Input struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// RenderSpec je hotový ComfyUI graf. Staví ho API, takže licenční
// vynucení a hashe modelů zůstávají na jednom místě.
type RenderSpec struct {
	RecipeID     string      `json:"recipe_id"`
	Graph        comfy.Graph `json:"graph"`
	SamplerNodes []string    `json:"sampler_nodes"`
	Inputs       []Input     `json:"inputs"`
}

// TrainSpec je zadání tréninku LoRA.
type TrainSpec struct {
	Trigger string  `json:"trigger"`
	Photos  []Input `json:"photos"`
}

// DeleteSpec je úklid po smazané identitě na GPU stroji.
type DeleteSpec struct {
	LoRAName string `json:"lora_name,omitempty"`
}

// AnalyzeSpec je zadání čtení rysů ze selfie. Prompt staví API
// z atributové tabulky, worker ho jen pošle vision modelu s fotkou.
type AnalyzeSpec struct {
	Prompt string `json:"prompt"`
	Photo  Input  `json:"photo"`
}

// AnalyzeResult je surová odpověď vision modelu. Parsuje a filtruje ji
// API, aby povolené hodnoty hlídalo jedno místo.
type AnalyzeResult struct {
	Content string `json:"content"`
}

// Progress je hlášení postupu (slouží zároveň jako heartbeat).
type Progress struct {
	Percent float64 `json:"percent"`
	Stage   string  `json:"stage,omitempty"`
	Step    int     `json:"step,omitempty"`
	Steps   int     `json:"steps,omitempty"`
}

// TrainResult je výsledek tréninku. LoRA zůstává na GPU stroji,
// API si drží jen jméno pro LoraLoader.
type TrainResult struct {
	LoRAName string  `json:"lora_name"`
	Trigger  string  `json:"trigger"`
	SizeMB   float64 `json:"size_mb"`
}

// FailRequest hlásí selhání. Retry=true vrátí job do fronty, pokud
// nevyčerpal pokusy (přechodná chyba, např. spadlý tunel).
type FailRequest struct {
	Error string `json:"error"`
	Retry bool   `json:"retry"`
}
