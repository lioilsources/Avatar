package train

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Fronta tréninků žije v API (job typu train); tady zůstává runner.

func TestDefaultConfigFitsStorageBudget(t *testing.T) {
	c := DefaultConfig()
	// Rank 16 dá ~44 MB, rozpočet je 30 MB na uživatele (§8.3).
	if c.Rank > 8 {
		t.Errorf("výchozí rank %d přesáhne storage rozpočet", c.Rank)
	}
	if c.LoRASubdir == "" {
		t.Error("user LoRA se nesmí míchat se stylovými — chybí podadresář")
	}
}

func TestLocalDeleteLoRAIgnoresMissingFile(t *testing.T) {
	dir := t.TempDir()
	c := DefaultConfig()
	c.SSHHost = ""
	c.LoRADir = dir
	r := NewScriptRunner(c)

	path := filepath.Join(dir, "avatar", "f1.safetensors")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteLoRA(context.Background(), "avatar/f1.safetensors"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("LoRA po smazání existuje")
	}
	// Opakované smazání není chyba — úklidový job se může zopakovat.
	if err := r.DeleteLoRA(context.Background(), "avatar/f1.safetensors"); err != nil {
		t.Fatalf("opakované smazání: %v", err)
	}
}
