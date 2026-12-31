package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/ol1n/avatar/api/internal/face"
	"github.com/ol1n/avatar/api/internal/recipe"
)

const faceCols = `id, device_id, created_at, source_photos, ref_crop, lora_path, lora_trigger, train_state, photos_pruned_at, traits`

func scanFace(row interface{ Scan(...any) error }) (*face.Face, error) {
	var (
		f              face.Face
		created, prune int64
		photos, state  string
		traits         string
	)
	if err := row.Scan(&f.ID, &f.DeviceID, &created, &photos, &f.RefCrop, &f.LoRAPath, &f.LoRATrigger, &state, &prune, &traits); err != nil {
		return nil, err
	}
	if traits != "" {
		if err := json.Unmarshal([]byte(traits), &f.Traits); err != nil {
			return nil, fmt.Errorf("rysy identity %s: %w", f.ID, err)
		}
		if f.Traits == nil {
			f.Traits = map[string]string{}
		}
	}
	f.CreatedAt = fromMS(created)
	f.PhotosPrunedAt = fromMS(prune)
	f.TrainState = face.TrainState(state)
	if err := json.Unmarshal([]byte(photos), &f.SourcePhotos); err != nil {
		return nil, fmt.Errorf("fotky identity %s: %w", f.ID, err)
	}
	return &f, nil
}

// CreateFace uloží novou identitu. CreatedAt doplní podle hodin storu.
func (s *Store) CreateFace(ctx context.Context, f *face.Face) error {
	if f.TrainState == "" {
		f.TrainState = face.TrainNone
	}
	photos, err := json.Marshal(f.SourcePhotos)
	if err != nil {
		return err
	}
	now := s.ms()
	f.CreatedAt = fromMS(now)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx, `INSERT INTO faces (id, device_id, created_at, source_photos, ref_crop, train_state)
		VALUES (?, ?, ?, ?, ?, ?)`, f.ID, f.DeviceID, now, string(photos), f.RefCrop, string(f.TrainState)); err != nil {
		return fmt.Errorf("založení identity: %w", err)
	}
	if err := auditTx(ctx, tx, now, f.DeviceID, "face.create", f.ID, fmt.Sprintf("photos=%d", len(f.SourcePhotos))); err != nil {
		return err
	}
	return tx.Commit()
}

// GetFace vrátí identitu. deviceID prázdné = bez kontroly vlastníka
// (jen pro worker a interní úklid).
func (s *Store) GetFace(ctx context.Context, deviceID, id string) (*face.Face, error) {
	q := `SELECT ` + faceCols + ` FROM faces WHERE id = ?`
	args := []any{id}
	if deviceID != "" {
		q += ` AND device_id = ?`
		args = append(args, deviceID)
	}
	f, err := scanFace(s.db.QueryRowContext(ctx, q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("načtení identity: %w", err)
	}
	return f, nil
}

// ListFaces vrátí identity zařízení, nejnovější první.
func (s *Store) ListFaces(ctx context.Context, deviceID string) ([]*face.Face, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+faceCols+` FROM faces WHERE device_id = ? ORDER BY created_at DESC, id`, deviceID)
	if err != nil {
		return nil, fmt.Errorf("seznam identit: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []*face.Face
	for rows.Next() {
		f, err := scanFace(rows)
		if err != nil {
			return nil, fmt.Errorf("seznam identit: %w", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("seznam identit: %w", err)
	}
	return out, nil
}

func (s *Store) CountFaces(ctx context.Context, deviceID string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM faces WHERE device_id = ?`, deviceID).Scan(&n); err != nil {
		return 0, fmt.Errorf("počet identit: %w", err)
	}
	return n, nil
}

// UpgradeFace povýší identitu na face_v2 po dotrénování LoRA (§4.3).
func (s *Store) UpgradeFace(ctx context.Context, id, loraPath, trigger string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE faces SET lora_path = ?, lora_trigger = ?, train_state = ? WHERE id = ?`,
		loraPath, trigger, string(face.TrainDone), id)
	if err != nil {
		return fmt.Errorf("povýšení identity: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetFaceTraits uloží rysy přečtené ze selfie. nil se ukládá jako prázdná
// mapa: analýza doběhla, jen nic nenašla.
func (s *Store) SetFaceTraits(ctx context.Context, id string, traits map[string]string) error {
	if traits == nil {
		traits = map[string]string{}
	}
	b, err := json.Marshal(traits)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE faces SET traits = ? WHERE id = ?`, string(b), id)
	if err != nil {
		return fmt.Errorf("uložení rysů: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// PrunePhotos je retence zdrojových fotek: nechá jen RefCrop, který
// potřebuje IP-Adapter pro každý další render. Vrací cesty k souborům,
// které má volající smazat z disku.
func (s *Store) PrunePhotos(ctx context.Context, id string) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	f, err := scanFace(tx.QueryRowContext(ctx, `SELECT `+faceCols+` FROM faces WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("načtení identity: %w", err)
	}

	var removed, kept []string
	for _, p := range f.SourcePhotos {
		if p == f.RefCrop {
			kept = append(kept, p)
		} else {
			removed = append(removed, p)
		}
	}
	keptJSON, _ := json.Marshal(kept)
	now := s.ms()
	if _, err := tx.ExecContext(ctx, `UPDATE faces SET source_photos = ?, photos_pruned_at = ? WHERE id = ?`,
		string(keptJSON), now, id); err != nil {
		return nil, fmt.Errorf("retence fotek: %w", err)
	}
	if err := auditTx(ctx, tx, now, f.DeviceID, "retention.photos", id, fmt.Sprintf("removed=%d", len(removed))); err != nil {
		return nil, err
	}
	return removed, tx.Commit()
}

// FacesForPhotoRetention najde identity, které mají ještě všechny fotky,
// jsou starší než before a nemají trénink ve frontě ani v běhu.
// Pojistka pro identity, u kterých se trénink nikdy nespustil.
func (s *Store) FacesForPhotoRetention(ctx context.Context, before time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM faces
		WHERE photos_pruned_at = 0 AND created_at < ? AND train_state NOT IN ('queued', 'running')`, before.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("identity pro retenci: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// DeleteResult je všechno, co po smazání identity musí uklidit volající.
type DeleteResult struct {
	Face *face.Face
	// ResultPaths jsou PNG výsledky renderů identity na disku API.
	ResultPaths []string
	// Changed jsou joby, které smazání ukončilo (pro SSE odběratele).
	Changed []Job
	// Cleanup je job typu delete pro worker (LoRA a pracovní soubory na GPU stroji).
	Cleanup Job
}

// DeleteFace smaže identitu, její recepty a výsledky a zařadí job delete
// pro worker. Všechno v jedné transakci: identita buď zmizí celá, nebo vůbec.
func (s *Store) DeleteFace(ctx context.Context, deviceID, id string) (*DeleteResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	f, err := scanFace(tx.QueryRowContext(ctx, `SELECT `+faceCols+` FROM faces WHERE id = ? AND device_id = ?`, id, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("načtení identity: %w", err)
	}
	now := s.ms()
	out := &DeleteResult{Face: f}

	rows, err := tx.QueryContext(ctx, `SELECT result_path FROM jobs WHERE face_id = ? AND result_path != ''`, id)
	if err != nil {
		return nil, fmt.Errorf("výsledky identity: %w", err)
	}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close() //nolint:errcheck
			return nil, err
		}
		out.ResultPaths = append(out.ResultPaths, p)
	}
	rows.Close() //nolint:errcheck

	// Běžící a čekající joby identity končí chybou; worker, který na
	// nějakém z nich zrovna pracuje, dostane při dalším hlášení 409.
	changedIDs, err := idsTx(ctx, tx, `SELECT id FROM jobs WHERE face_id = ? AND type != 'delete' AND status IN ('queued', 'running')`, id)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status = 'error', error = 'identita smazána', finished_at = ?
		WHERE face_id = ? AND type != 'delete' AND status IN ('queued', 'running')`, now, id); err != nil {
		return nil, fmt.Errorf("ukončení jobů: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET result_path = '' WHERE face_id = ?`, id); err != nil {
		return nil, fmt.Errorf("odpojení výsledků: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM recipes WHERE face_id = ?`, id); err != nil {
		return nil, fmt.Errorf("mazání receptů: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM faces WHERE id = ?`, id); err != nil {
		return nil, fmt.Errorf("mazání identity: %w", err)
	}

	payload, _ := json.Marshal(DeletePayload{LoRAName: f.LoRAPath})
	out.Cleanup = Job{
		ID:       uuid.NewString(),
		DeviceID: deviceID,
		Type:     TypeDelete,
		Status:   StatusQueued,
		FaceID:   id,
		Payload:  payload,
	}
	if err := insertJobTx(ctx, tx, &out.Cleanup, now); err != nil {
		return nil, err
	}
	if err := auditTx(ctx, tx, now, deviceID, "face.delete", id, fmt.Sprintf("results=%d lora=%t", len(out.ResultPaths), f.LoRAPath != "")); err != nil {
		return nil, err
	}

	for _, jid := range changedIDs {
		j, err := getJobTx(ctx, tx, jid)
		if err != nil {
			return nil, err
		}
		out.Changed = append(out.Changed, *j)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, j := range out.Changed {
		s.hub.Publish(j)
	}
	return out, nil
}

// EnqueueCleanup zařadí job delete bez identity — pro LoRA, která doběhla
// až po smazání identity a na GPU stroji by jinak zůstala bez vlastníka.
func (s *Store) EnqueueCleanup(ctx context.Context, faceID, loraName string) (*Job, error) {
	payload, _ := json.Marshal(DeletePayload{LoRAName: loraName})
	j := &Job{ID: uuid.NewString(), Type: TypeDelete, Status: StatusQueued, FaceID: faceID, Payload: payload}
	if err := s.CreateJob(ctx, j); err != nil {
		return nil, err
	}
	return j, nil
}

// ---------------------------------------------------------------- recepty

// PutRecipe uloží recept (vloží nebo přepíše, např. po doplnění hashů modelů).
func (s *Store) PutRecipe(ctx context.Context, deviceID string, r *recipe.Recipe) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO recipes (id, device_id, face_id, body, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET body = excluded.body`,
		r.ID, deviceID, r.FaceID, string(body), r.CreatedAt.UnixMilli())
	if err != nil {
		return fmt.Errorf("uložení receptu: %w", err)
	}
	return nil
}

// GetRecipe vrátí recept. deviceID prázdné = bez kontroly vlastníka.
func (s *Store) GetRecipe(ctx context.Context, deviceID, id string) (*recipe.Recipe, error) {
	q := `SELECT body FROM recipes WHERE id = ?`
	args := []any{id}
	if deviceID != "" {
		q += ` AND device_id = ?`
		args = append(args, deviceID)
	}
	var body string
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("načtení receptu: %w", err)
	}
	var r recipe.Recipe
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		return nil, fmt.Errorf("recept %s: %w", id, err)
	}
	return &r, nil
}

func idsTx(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("dotaz na id: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
