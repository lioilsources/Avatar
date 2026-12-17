package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/ol1n/avatar/api/internal/face"
	"github.com/ol1n/avatar/api/internal/recipe"
)

// clock jsou ručně posouvané hodiny — testy nesmí záviset na skutečném čase.
type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func open(t *testing.T) (*Store, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)}
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "avatar.db"), c.now)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, c
}

func device(t *testing.T, s *Store) string {
	t.Helper()
	id, _, err := s.CreateDevice(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func newFace(t *testing.T, s *Store, dev, id string) *face.Face {
	t.Helper()
	f := &face.Face{ID: id, DeviceID: dev, SourcePhotos: []string{"/s/" + id + "/00.jpg", "/s/" + id + "/01.jpg"}}
	f.RefCrop = f.SourcePhotos[0]
	if err := s.CreateFace(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestMigrationsAreIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	now := func() time.Time { return time.Unix(0, 0) }
	for i := 0; i < 2; i++ {
		s, err := Open(context.Background(), path, now)
		if err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		_ = s.Close()
	}
}

func TestDeviceTokenIsHashed(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	id, token, err := s.CreateDevice(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(token) < 40 {
		t.Fatalf("token je krátký: %q", token)
	}
	got, err := s.DeviceByToken(ctx, token)
	if err != nil || got != id {
		t.Fatalf("DeviceByToken = %q, %v", got, err)
	}
	if _, err := s.DeviceByToken(ctx, "cizi"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("neznámý token: %v", err)
	}
	var stored string
	if err := s.db.QueryRow(`SELECT token_hash FROM devices WHERE id = ?`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == token {
		t.Fatal("token je v databázi v čitelné podobě")
	}
}

func TestConsentNeedsBothConfirmations(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	dev := device(t, s)
	if ok, _ := s.HasConsent(ctx, dev); ok {
		t.Fatal("nové zařízení má souhlas")
	}
	if err := s.AddConsent(ctx, dev, Consent{Version: "1", Adult: true}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.HasConsent(ctx, dev); ok {
		t.Fatal("souhlas bez potvrzení vlastního obličeje stačil")
	}
	if err := s.AddConsent(ctx, dev, Consent{Version: "1", Adult: true, OwnFace: true}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.HasConsent(ctx, dev); !ok {
		t.Fatal("platný souhlas nebyl uznán")
	}
}

func TestFaceIsolatedByDevice(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	a, b := device(t, s), device(t, s)
	newFace(t, s, a, "f1")

	if _, err := s.GetFace(ctx, a, "f1"); err != nil {
		t.Fatalf("vlastník nevidí identitu: %v", err)
	}
	if _, err := s.GetFace(ctx, b, "f1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cizí zařízení vidí identitu: %v", err)
	}
	if _, err := s.DeleteFace(ctx, b, "f1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cizí zařízení smazalo identitu: %v", err)
	}
}

func TestClaimOrderAndLifecycle(t *testing.T) {
	s, c := open(t)
	ctx := context.Background()
	dev := device(t, s)
	newFace(t, s, dev, "f1")

	for _, j := range []*Job{
		{ID: "t1", DeviceID: dev, Type: TypeTrain, FaceID: "f1"},
		{ID: "r1", DeviceID: dev, Type: TypeRender, FaceID: "f1"},
		{ID: "d1", Type: TypeDelete, FaceID: "gone"},
	} {
		if err := s.CreateJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		c.advance(time.Second)
	}
	if f, _ := s.GetFace(ctx, dev, "f1"); f.TrainState != face.TrainQueued {
		t.Fatalf("train_state po zařazení = %s", f.TrainState)
	}

	// Úklid má přednost, pak render, pak trénink.
	want := []string{"d1", "r1", "t1"}
	for _, id := range want {
		j, err := s.Claim(ctx, "w", []JobType{TypeRender, TypeTrain, TypeDelete})
		if err != nil || j == nil || j.ID != id {
			t.Fatalf("claim = %+v, %v; čekán %s", j, err, id)
		}
		if j.Status != StatusRunning || j.Attempts != 1 || j.ClaimedBy != "w" {
			t.Fatalf("claimnutý job = %+v", j)
		}
	}
	if j, err := s.Claim(ctx, "w", []JobType{TypeRender}); j != nil || err != nil {
		t.Fatalf("prázdná fronta vrátila %+v, %v", j, err)
	}
	if f, _ := s.GetFace(ctx, dev, "f1"); f.TrainState != face.TrainRunning {
		t.Fatalf("train_state po claimu = %s", f.TrainState)
	}

	// Cizí worker nesmí hlásit postup.
	if _, err := s.SetProgress(ctx, "r1", "jiny", Progress{Percent: 10}); !errors.Is(err, ErrConflict) {
		t.Fatalf("cizí worker: %v", err)
	}
	j, err := s.SetProgress(ctx, "r1", "w", Progress{Percent: 40, Stage: "running"})
	if err != nil || j.Percent != 40 {
		t.Fatalf("progress = %+v, %v", j, err)
	}
	// Postup necouvá.
	j, _ = s.SetProgress(ctx, "r1", "w", Progress{Percent: 20})
	if j.Percent != 40 {
		t.Fatalf("postup couvl na %v", j.Percent)
	}

	c.advance(20 * time.Second)
	j, err = s.Complete(ctx, "r1", "w", "/r/r1.png")
	if err != nil || j.Status != StatusDone || j.ResultPath != "/r/r1.png" || j.Duration() != 20*time.Second {
		t.Fatalf("complete = %+v, %v", j, err)
	}
	if _, err := s.Complete(ctx, "r1", "w", "x"); !errors.Is(err, ErrConflict) {
		t.Fatalf("dvojí dokončení: %v", err)
	}
}

func TestFailRetriesUntilAttemptsRunOut(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	dev := device(t, s)
	if err := s.CreateJob(ctx, &Job{ID: "r1", DeviceID: dev, Type: TypeRender}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		if _, err := s.Claim(ctx, "w", []JobType{TypeRender}); err != nil {
			t.Fatal(err)
		}
		j, err := s.Fail(ctx, "r1", "w", "comfy spadlo", true, 2)
		if err != nil {
			t.Fatal(err)
		}
		want := StatusQueued
		if i == 2 {
			want = StatusError
		}
		if j.Status != want {
			t.Fatalf("pokus %d: stav %s, čekán %s", i, j.Status, want)
		}
	}
}

func TestReapStaleRequeuesThenFails(t *testing.T) {
	s, c := open(t)
	ctx := context.Background()
	dev := device(t, s)
	newFace(t, s, dev, "f1")
	if err := s.CreateJob(ctx, &Job{ID: "t1", DeviceID: dev, Type: TypeTrain, FaceID: "f1"}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Claim(ctx, "w", []JobType{TypeTrain}); err != nil {
		t.Fatal(err)
	}
	c.advance(time.Minute)
	if got, _ := s.ReapStale(ctx, c.now().Add(-5*time.Minute), 2); len(got) != 0 {
		t.Fatalf("čerstvý job byl vrácen: %+v", got)
	}
	c.advance(10 * time.Minute)
	got, err := s.ReapStale(ctx, c.now().Add(-5*time.Minute), 2)
	if err != nil || len(got) != 1 || got[0].Status != StatusQueued {
		t.Fatalf("reap #1 = %+v, %v", got, err)
	}
	if f, _ := s.GetFace(ctx, dev, "f1"); f.TrainState != face.TrainQueued {
		t.Fatalf("train_state po vrácení = %s", f.TrainState)
	}

	if _, err := s.Claim(ctx, "w2", []JobType{TypeTrain}); err != nil {
		t.Fatal(err)
	}
	c.advance(10 * time.Minute)
	got, _ = s.ReapStale(ctx, c.now().Add(-5*time.Minute), 2)
	if len(got) != 1 || got[0].Status != StatusError {
		t.Fatalf("reap #2 = %+v", got)
	}
	if f, _ := s.GetFace(ctx, dev, "f1"); f.TrainState != face.TrainFailed {
		t.Fatalf("train_state po vyčerpání pokusů = %s", f.TrainState)
	}
}

func TestReleaseDoesNotCountAttempt(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	if err := s.CreateJob(ctx, &Job{ID: "r1", Type: TypeRender}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, "w", []JobType{TypeRender}); err != nil {
		t.Fatal(err)
	}
	j, err := s.Release(ctx, "r1", "w")
	if err != nil || j.Status != StatusQueued || j.Attempts != 0 {
		t.Fatalf("release = %+v, %v", j, err)
	}
}

func TestDeleteFaceCascades(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	dev := device(t, s)
	newFace(t, s, dev, "f1")
	if err := s.UpgradeFace(ctx, "f1", "avatar/f1.safetensors", "ohwx"); err != nil {
		t.Fatal(err)
	}
	rec := &recipe.Recipe{ID: "rc1", FaceID: "f1", PresetID: "p"}
	if err := s.PutRecipe(ctx, dev, rec); err != nil {
		t.Fatal(err)
	}
	for _, j := range []*Job{
		{ID: "done", DeviceID: dev, Type: TypeRender, FaceID: "f1", RecipeID: "rc1"},
		{ID: "wait", DeviceID: dev, Type: TypeRender, FaceID: "f1", RecipeID: "rc1"},
	} {
		if err := s.CreateJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Claim(ctx, "w", []JobType{TypeRender}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, "done", "w", "/r/done.png"); err != nil {
		t.Fatal(err)
	}

	res, err := s.DeleteFace(ctx, dev, "f1")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ResultPaths) != 1 || res.ResultPaths[0] != "/r/done.png" {
		t.Errorf("výsledky k smazání = %v", res.ResultPaths)
	}
	if len(res.Changed) != 1 || res.Changed[0].ID != "wait" || res.Changed[0].Status != StatusError {
		t.Errorf("ukončené joby = %+v", res.Changed)
	}
	if res.Cleanup.Type != TypeDelete || string(res.Cleanup.Payload) != `{"lora_name":"avatar/f1.safetensors"}` {
		t.Errorf("úklidový job = %+v (%s)", res.Cleanup, res.Cleanup.Payload)
	}
	if _, err := s.GetFace(ctx, dev, "f1"); !errors.Is(err, ErrNotFound) {
		t.Error("identita po smazání existuje")
	}
	if _, err := s.GetRecipe(ctx, dev, "rc1"); !errors.Is(err, ErrNotFound) {
		t.Error("recept po smazání identity existuje")
	}
	if j, _ := s.GetJob(ctx, dev, "done"); j.ResultPath != "" {
		t.Error("job drží cestu ke smazanému výsledku")
	}
	if j, _ := s.Claim(ctx, "w", []JobType{TypeDelete}); j == nil || j.ID != res.Cleanup.ID {
		t.Errorf("úklidový job není ve frontě: %+v", j)
	}
}

func TestPrunePhotosKeepsRefCrop(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	dev := device(t, s)
	f := newFace(t, s, dev, "f1")

	removed, err := s.PrunePhotos(ctx, "f1")
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != f.SourcePhotos[1] {
		t.Fatalf("smazané fotky = %v", removed)
	}
	got, _ := s.GetFace(ctx, dev, "f1")
	if len(got.SourcePhotos) != 1 || got.SourcePhotos[0] != f.RefCrop || got.PhotosPrunedAt.IsZero() {
		t.Fatalf("identita po retenci = %+v", got)
	}
}

func TestPhotoRetentionSkipsTrainingFaces(t *testing.T) {
	s, c := open(t)
	ctx := context.Background()
	dev := device(t, s)
	newFace(t, s, dev, "idle")
	newFace(t, s, dev, "training")
	if err := s.CreateJob(ctx, &Job{ID: "t", DeviceID: dev, Type: TypeTrain, FaceID: "training"}); err != nil {
		t.Fatal(err)
	}
	c.advance(8 * 24 * time.Hour)
	ids, err := s.FacesForPhotoRetention(ctx, c.now().Add(-7*24*time.Hour))
	if err != nil || len(ids) != 1 || ids[0] != "idle" {
		t.Fatalf("retence = %v, %v", ids, err)
	}
}

func TestExpireResultsAfterRetention(t *testing.T) {
	s, c := open(t)
	ctx := context.Background()
	if err := s.CreateJob(ctx, &Job{ID: "r1", Type: TypeRender}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, "w", []JobType{TypeRender}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, "r1", "w", "/r/r1.png"); err != nil {
		t.Fatal(err)
	}
	c.advance(29 * 24 * time.Hour)
	if p, _ := s.ExpireResults(ctx, c.now().Add(-30*24*time.Hour)); len(p) != 0 {
		t.Fatalf("výsledek vypršel předčasně: %v", p)
	}
	c.advance(2 * 24 * time.Hour)
	p, err := s.ExpireResults(ctx, c.now().Add(-30*24*time.Hour))
	if err != nil || len(p) != 1 || p[0] != "/r/r1.png" {
		t.Fatalf("retence = %v, %v", p, err)
	}
	if j, _ := s.GetJob(ctx, "", "r1"); !j.ResultExpired || j.ResultPath != "" {
		t.Fatalf("job po retenci = %+v", j)
	}
}

func TestHubDeliversUpdates(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	if err := s.CreateJob(ctx, &Job{ID: "r1", Type: TypeRender}); err != nil {
		t.Fatal(err)
	}
	ch, cancel := s.Hub().Subscribe("r1")
	defer cancel()
	if _, err := s.Claim(ctx, "w", []JobType{TypeRender}); err != nil {
		t.Fatal(err)
	}
	select {
	case j := <-ch:
		if j.Status != StatusRunning {
			t.Fatalf("hub poslal %s", j.Status)
		}
	default:
		t.Fatal("hub nic neposlal")
	}
}

// TestTraitsMigrationKeepsOldFaces: databáze ze schématu 0001 s identitou
// projde migrací 0002 a identita má rysy „ještě nedoběhlo“ (nil).
func TestTraitsMigrationKeepsOldFaces(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	initSQL, err := migrationsFS.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		string(initSQL),
		`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`,
		`INSERT INTO schema_migrations VALUES (1, '0001_init.sql', 0)`,
		`INSERT INTO devices (id, token_hash, created_at) VALUES ('d1', 'h', 0)`,
		`INSERT INTO faces (id, device_id, created_at, ref_crop) VALUES ('f1', 'd1', 0, '/s/f1/00.jpg')`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_ = db.Close()

	s, err := Open(ctx, path, func() time.Time { return time.Unix(0, 0) })
	if err != nil {
		t.Fatalf("migrace staré databáze: %v", err)
	}
	defer s.Close() //nolint:errcheck
	f, err := s.GetFace(ctx, "d1", "f1")
	if err != nil {
		t.Fatal(err)
	}
	if f.Traits != nil {
		t.Fatalf("stará identita má rysy %v", f.Traits)
	}

	if err := s.SetFaceTraits(ctx, "f1", nil); err != nil {
		t.Fatal(err)
	}
	if f, _ = s.GetFace(ctx, "d1", "f1"); f.Traits == nil || len(f.Traits) != 0 {
		t.Fatalf("prázdná analýza = %#v, čekána prázdná mapa", f.Traits)
	}
	if err := s.SetFaceTraits(ctx, "f1", map[string]string{"gender": "man", "beard": "full_beard"}); err != nil {
		t.Fatal(err)
	}
	if f, _ = s.GetFace(ctx, "d1", "f1"); f.Traits["beard"] != "full_beard" || len(f.Traits) != 2 {
		t.Fatalf("rysy = %v", f.Traits)
	}
	if err := s.SetFaceTraits(ctx, "nic", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rysy neexistující identity: %v", err)
	}
}

func TestAnalyzeIsClaimedBeforeTraining(t *testing.T) {
	s, c := open(t)
	ctx := context.Background()
	dev := device(t, s)
	newFace(t, s, dev, "f1")
	if err := s.CreateJob(ctx, &Job{ID: "t", DeviceID: dev, Type: TypeTrain, FaceID: "f1"}); err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	if err := s.CreateJob(ctx, &Job{ID: "a", DeviceID: dev, Type: TypeAnalyze, FaceID: "f1"}); err != nil {
		t.Fatal(err)
	}
	j, err := s.Claim(ctx, "w", []JobType{TypeTrain, TypeAnalyze})
	if err != nil || j == nil || j.ID != "a" {
		t.Fatalf("první přidělený job = %+v, %v", j, err)
	}
}
