package config

import "testing"

func TestParseModeDefaultsToLocal(t *testing.T) {
	for in, want := range map[string]Mode{"": ModeLocal, "local": ModeLocal, "api": ModeAPI, "worker": ModeWorker} {
		got, err := ParseMode(in)
		if err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseMode("gpu"); err == nil {
		t.Error("neznámý režim prošel")
	}
}

func TestAPIModeNeedsWorkerToken(t *testing.T) {
	t.Setenv("WORKER_TOKEN", "")
	t.Setenv("AVATAR_DATA_DIR", "../../../data")
	t.Setenv("AVATAR_STORAGE_DIR", t.TempDir())
	if _, err := Load(ModeAPI); err == nil {
		t.Fatal("režim api nastartoval bez WORKER_TOKEN")
	}
	if _, err := Load(ModeLocal); err != nil {
		t.Fatalf("režim local: %v", err)
	}
}
