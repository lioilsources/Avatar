package face

import "testing"

func TestVersionReflectsLoRAAvailability(t *testing.T) {
	f := &Face{ID: "x", TrainState: TrainNone}
	if f.Version() != V1 {
		t.Errorf("čerstvá identita je verze %d, čekáno 1", f.Version())
	}

	// Samotná cesta k LoRA nestačí — dokud trénink neskončil stavem done,
	// soubor nemusí být kompletní.
	f.LoRAPath = "avatar/x.safetensors"
	f.TrainState = TrainRunning
	if f.Version() != V1 {
		t.Errorf("identita s běžícím tréninkem je verze %d, čekáno 1", f.Version())
	}

	f.TrainState = TrainDone
	if f.Version() != V2 {
		t.Errorf("dotrénovaná identita je verze %d, čekáno 2", f.Version())
	}
}

func TestFailedTrainingStaysV1(t *testing.T) {
	// Když trénink selže, identita musí zůstat na v1 — jinak by graf
	// odkazoval na LoRA, která neexistuje, a render by spadl.
	f := &Face{ID: "x", LoRAPath: "avatar/x.safetensors", TrainState: TrainFailed}
	if f.Version() != V1 {
		t.Fatalf("identita po selhaném tréninku je verze %d, čekáno 1", f.Version())
	}
}
