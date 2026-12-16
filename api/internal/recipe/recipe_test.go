package recipe

import (
	"testing"
	"time"

	"github.com/ol1n/avatar/api/internal/attrs"
)

func base() *Recipe {
	return &Recipe{
		ID:            "r1",
		FaceID:        "f1",
		PresetID:      "studio-headshot",
		PresetVersion: 1,
		Attrs:         attrs.Vector{"eye_color": "blue", "lips_fullness": 0.5},
		Seed:          42,
		FaceVersion:   1,
		ModelHashes:   map[string]string{"checkpoint": "sd_xl_base_1.0"},
		CreatedAt:     time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC),
	}
}

// TestFingerprintIsStable je podmínka cache: stejné vstupy musí dát stejný
// otisk pokaždé, jinak by cache nikdy netrefila.
func TestFingerprintIsStable(t *testing.T) {
	r := base()
	first := r.Fingerprint()
	for range 100 {
		if got := r.Fingerprint(); got != first {
			t.Fatalf("otisk není stabilní: %q vs %q", first, got)
		}
	}
}

// TestFingerprintIgnoresIdentityAndTime — otisk popisuje vstupy renderu,
// ne konkrétní záznam. Dva recepty se stejnými vstupy musí dát stejný
// obrázek, i když vznikly v jinou dobu a mají jiné id.
func TestFingerprintIgnoresIdentityAndTime(t *testing.T) {
	a := base()
	b := base()
	b.ID = "uplne-jine-id"
	b.CreatedAt = b.CreatedAt.Add(72 * time.Hour)
	b.ParentID = "neco"

	if a.Fingerprint() != b.Fingerprint() {
		t.Fatal("otisk se změnil kvůli id nebo času, což nemá vliv na výsledek")
	}
}

func TestFingerprintChangesWithRenderInputs(t *testing.T) {
	orig := base().Fingerprint()

	cases := map[string]func(*Recipe){
		"seed":           func(r *Recipe) { r.Seed = 43 },
		"atribut":        func(r *Recipe) { r.Attrs["eye_color"] = "green" },
		"preset":         func(r *Recipe) { r.PresetID = "jiny" },
		"verze presetu":  func(r *Recipe) { r.PresetVersion = 2 },
		"identita":       func(r *Recipe) { r.FaceID = "f2" },
		"verze identity": func(r *Recipe) { r.FaceVersion = 2 },
		"model":          func(r *Recipe) { r.ModelHashes["checkpoint"] = "jiny_model" },
	}

	for name, mutate := range cases {
		r := base()
		mutate(r)
		if r.Fingerprint() == orig {
			t.Errorf("změna %q nezměnila otisk, ale mění výsledek renderu", name)
		}
	}
}

// TestFaceVersionInFingerprint je jádro rerenderu po dotrénování (§4.2):
// tentýž recept s face_v2 musí dát jiný otisk než s face_v1, jinak by
// cache vrátila starý obrázek a zlepšení by se nikdy neprojevilo.
func TestFaceVersionChangesFingerprint(t *testing.T) {
	v1 := base()
	v2 := base()
	v2.FaceVersion = 2

	if v1.Fingerprint() == v2.Fingerprint() {
		t.Fatal("face_v1 a face_v2 mají stejný otisk — rerender by vrátil starý obrázek z cache")
	}
}
