package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ol1n/avatar/api/internal/face"
)

// JobType rozlišuje, co má worker udělat.
type JobType string

const (
	TypeRender JobType = "render"
	TypeTrain  JobType = "train"
	// TypeDelete maže LoRA a pracovní soubory identity na GPU stroji.
	TypeDelete JobType = "delete"
	// TypeAnalyze čte rysy ze selfie vision modelem na GPU stroji.
	TypeAnalyze JobType = "analyze"
)

type Status string

const (
	StatusQueued  Status = "queued"
	StatusRunning Status = "running"
	StatusDone    Status = "done"
	StatusError   Status = "error"
)

// Terminal říká, jestli se stav jobu už nezmění.
func (s Status) Terminal() bool { return s == StatusDone || s == StatusError }

// TrainPayload je zadání tréninku.
type TrainPayload struct {
	Trigger string `json:"trigger"`
}

// DeletePayload je zadání úklidu na GPU stroji.
type DeletePayload struct {
	LoRAName string `json:"lora_name,omitempty"`
}

// Job je jedna položka fronty: render, trénink nebo úklid.
type Job struct {
	ID       string          `json:"id"`
	DeviceID string          `json:"-"`
	Type     JobType         `json:"type"`
	Status   Status          `json:"status"`
	FaceID   string          `json:"face_id,omitempty"`
	RecipeID string          `json:"recipe_id,omitempty"`
	PresetID string          `json:"preset_id,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`

	Percent float64 `json:"percent"`
	Stage   string  `json:"stage,omitempty"`
	Step    int     `json:"step,omitempty"`
	Steps   int     `json:"steps,omitempty"`
	Error   string  `json:"error,omitempty"`

	Attempts    int       `json:"attempts"`
	ClaimedBy   string    `json:"-"`
	HeartbeatAt time.Time `json:"-"`

	// ResultPath je cesta k PNG na disku. Klient ji nedostane —
	// dostane URL, která se na ni namapuje.
	ResultPath    string `json:"-"`
	ResultExpired bool   `json:"-"`

	Created  time.Time `json:"created_at"`
	Started  time.Time `json:"started_at,omitempty"`
	Finished time.Time `json:"finished_at,omitempty"`
}

// Duration vrátí, jak dlouho job běžel. Neskončený job nemá délku.
func (j *Job) Duration() time.Duration {
	if j.Started.IsZero() || j.Finished.IsZero() {
		return 0
	}
	return j.Finished.Sub(j.Started)
}

const jobCols = `id, device_id, type, status, face_id, recipe_id, preset_id, payload, percent, stage, step, steps,
	error, attempts, claimed_by, heartbeat_at, result_path, result_expired, created_at, started_at, finished_at`

func scanJob(row interface{ Scan(...any) error }) (*Job, error) {
	var (
		j                         Job
		typ, status, payload      string
		hb, created, started, fin int64
	)
	err := row.Scan(&j.ID, &j.DeviceID, &typ, &status, &j.FaceID, &j.RecipeID, &j.PresetID, &payload,
		&j.Percent, &j.Stage, &j.Step, &j.Steps, &j.Error, &j.Attempts, &j.ClaimedBy, &hb,
		&j.ResultPath, &j.ResultExpired, &created, &started, &fin)
	if err != nil {
		return nil, err
	}
	j.Type, j.Status, j.Payload = JobType(typ), Status(status), json.RawMessage(payload)
	j.HeartbeatAt, j.Created, j.Started, j.Finished = fromMS(hb), fromMS(created), fromMS(started), fromMS(fin)
	return &j, nil
}

func insertJobTx(ctx context.Context, tx *sql.Tx, j *Job, now int64) error {
	if j.Status == "" {
		j.Status = StatusQueued
	}
	if len(j.Payload) == 0 {
		j.Payload = json.RawMessage("{}")
	}
	j.Created = fromMS(now)
	_, err := tx.ExecContext(ctx, `INSERT INTO jobs (id, device_id, type, status, face_id, recipe_id, preset_id, payload, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.DeviceID, string(j.Type), string(j.Status), j.FaceID, j.RecipeID, j.PresetID, string(j.Payload), now)
	if err != nil {
		return fmt.Errorf("založení jobu: %w", err)
	}
	return syncTrainStateTx(ctx, tx, j)
}

func getJobTx(ctx context.Context, tx *sql.Tx, id string) (*Job, error) {
	j, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("načtení jobu: %w", err)
	}
	return j, nil
}

// syncTrainStateTx drží train_state identity v souladu s jejím tréninkovým
// jobem, aby UI vidělo stav bez dotazu do fronty.
func syncTrainStateTx(ctx context.Context, tx *sql.Tx, j *Job) error {
	if j.Type != TypeTrain || j.FaceID == "" {
		return nil
	}
	var st face.TrainState
	switch j.Status {
	case StatusQueued:
		st = face.TrainQueued
	case StatusRunning:
		st = face.TrainRunning
	case StatusDone:
		st = face.TrainDone
	case StatusError:
		st = face.TrainFailed
	default:
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE faces SET train_state = ? WHERE id = ?`, string(st), j.FaceID); err != nil {
		return fmt.Errorf("stav tréninku identity: %w", err)
	}
	return nil
}

// CreateJob zařadí job do fronty.
func (s *Store) CreateJob(ctx context.Context, j *Job) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := insertJobTx(ctx, tx, j, s.ms()); err != nil {
		return err
	}
	return tx.Commit()
}

// GetJob vrátí job. deviceID prázdné = bez kontroly vlastníka (worker).
func (s *Store) GetJob(ctx context.Context, deviceID, id string) (*Job, error) {
	q := `SELECT ` + jobCols + ` FROM jobs WHERE id = ?`
	args := []any{id}
	if deviceID != "" {
		q += ` AND device_id = ?`
		args = append(args, deviceID)
	}
	j, err := scanJob(s.db.QueryRowContext(ctx, q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("načtení jobu: %w", err)
	}
	return j, nil
}

// LatestJob vrátí nejnovější job daného typu pro identitu.
func (s *Store) LatestJob(ctx context.Context, faceID string, typ JobType) (*Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE face_id = ? AND type = ?
		ORDER BY created_at DESC, rowid DESC LIMIT 1`, faceID, string(typ)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("poslední job identity: %w", err)
	}
	return j, nil
}

// CountJobsSince spočítá joby zařízení daného typu od okamžiku since —
// podklad pro denní limity.
func (s *Store) CountJobsSince(ctx context.Context, deviceID string, typ JobType, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE device_id = ? AND type = ? AND created_at >= ?`,
		deviceID, string(typ), since.UnixMilli()).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("počet jobů: %w", err)
	}
	return n, nil
}

// Claim přidělí workeru nejstarší čekající job z daných typů. Úklid má
// přednost (GDPR a je levný), pak interaktivní rendery a analýza selfie
// (trvá pár sekund a appka na ni čeká), nakonec trénink.
// Vrací nil, nil, když není co dělat.
func (s *Store) Claim(ctx context.Context, worker string, types []JobType) (*Job, error) {
	if len(types) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	ph := strings.TrimSuffix(strings.Repeat("?,", len(types)), ",")
	args := make([]any, 0, len(types))
	for _, t := range types {
		args = append(args, string(t))
	}
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM jobs WHERE status = 'queued' AND type IN (`+ph+`)
		ORDER BY CASE type WHEN 'delete' THEN 0 WHEN 'render' THEN 1 WHEN 'analyze' THEN 1 ELSE 2 END, created_at, rowid LIMIT 1`, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("výběr jobu: %w", err)
	}

	now := s.ms()
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status = 'running', claimed_by = ?, heartbeat_at = ?,
		attempts = attempts + 1, started_at = ?, stage = '', error = '' WHERE id = ?`, worker, now, now, id); err != nil {
		return nil, fmt.Errorf("přidělení jobu: %w", err)
	}
	j, err := getJobTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := syncTrainStateTx(ctx, tx, j); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.hub.Publish(*j)
	return j, nil
}

// Progress je hlášení postupu od workeru.
type Progress struct {
	Percent float64 `json:"percent"`
	Stage   string  `json:"stage,omitempty"`
	Step    int     `json:"step,omitempty"`
	Steps   int     `json:"steps,omitempty"`
}

// update provede změnu běžícího jobu, který drží worker. Job v jiném stavu
// nebo cizí worker = ErrConflict (job mezitím vypršel nebo byl zrušen).
func (s *Store) update(ctx context.Context, id, worker string, fn func(tx *sql.Tx, j *Job, now int64) error) (*Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	j, err := getJobTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if j.Status != StatusRunning || j.ClaimedBy != worker {
		return nil, ErrConflict
	}
	now := s.ms()
	if err := fn(tx, j, now); err != nil {
		return nil, err
	}
	j, err = getJobTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := syncTrainStateTx(ctx, tx, j); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.hub.Publish(*j)
	return j, nil
}

// Heartbeat prodlouží claim jobu.
func (s *Store) Heartbeat(ctx context.Context, id, worker string) error {
	_, err := s.update(ctx, id, worker, func(tx *sql.Tx, _ *Job, now int64) error {
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET heartbeat_at = ? WHERE id = ?`, now, id)
		return err
	})
	return err
}

// SetProgress zapíše postup a zároveň slouží jako heartbeat.
func (s *Store) SetProgress(ctx context.Context, id, worker string, p Progress) (*Job, error) {
	return s.update(ctx, id, worker, func(tx *sql.Tx, j *Job, now int64) error {
		pct := p.Percent
		if pct < j.Percent {
			pct = j.Percent // ukazatel nesmí couvat
		}
		stage := p.Stage
		if stage == "" {
			stage = j.Stage
		}
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET percent = ?, stage = ?, step = ?, steps = ?, heartbeat_at = ? WHERE id = ?`,
			pct, stage, p.Step, p.Steps, now, id)
		return err
	})
}

// Complete označí job za hotový. resultPath je PNG renderu (u ostatních typů prázdné).
func (s *Store) Complete(ctx context.Context, id, worker, resultPath string) (*Job, error) {
	return s.update(ctx, id, worker, func(tx *sql.Tx, _ *Job, now int64) error {
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET status = 'done', percent = 100, stage = 'hotovo', result_path = ?,
			finished_at = ?, heartbeat_at = ? WHERE id = ?`, resultPath, now, now, id)
		return err
	})
}

// Fail ohlásí selhání. retry=true vrátí job do fronty, pokud nevyčerpal
// pokusy; jinak job končí chybou.
func (s *Store) Fail(ctx context.Context, id, worker, msg string, retry bool, maxAttempts int) (*Job, error) {
	return s.update(ctx, id, worker, func(tx *sql.Tx, j *Job, now int64) error {
		if retry && j.Attempts < maxAttempts {
			_, err := tx.ExecContext(ctx, `UPDATE jobs SET status = 'queued', claimed_by = '', stage = '', error = ? WHERE id = ?`, msg, id)
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET status = 'error', error = ?, finished_at = ? WHERE id = ?`, msg, now, id)
		return err
	})
}

// Release vrátí job do fronty bez započtení pokusu — worker ztratil
// lease na GPU dřív, než job dokončil.
func (s *Store) Release(ctx context.Context, id, worker string) (*Job, error) {
	return s.update(ctx, id, worker, func(tx *sql.Tx, _ *Job, _ int64) error {
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET status = 'queued', claimed_by = '', stage = '',
			attempts = MAX(attempts - 1, 0) WHERE id = ?`, id)
		return err
	})
}

// ReapStale vrátí do fronty joby, jejichž worker přestal posílat heartbeat.
// Job, který vyčerpal pokusy, končí chybou. Vrací změněné joby.
func (s *Store) ReapStale(ctx context.Context, staleBefore time.Time, maxAttempts int) ([]Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	ids, err := idsTx(ctx, tx, `SELECT id FROM jobs WHERE status = 'running' AND heartbeat_at < ?`, staleBefore.UnixMilli())
	if err != nil {
		return nil, err
	}
	now := s.ms()
	var out []Job
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET
			status = CASE WHEN attempts >= ? THEN 'error' ELSE 'queued' END,
			error = CASE WHEN attempts >= ? THEN 'worker přestal odpovídat' ELSE error END,
			finished_at = CASE WHEN attempts >= ? THEN ? ELSE finished_at END,
			claimed_by = '', stage = '' WHERE id = ?`, maxAttempts, maxAttempts, maxAttempts, now, id); err != nil {
			return nil, fmt.Errorf("vrácení jobu %s: %w", id, err)
		}
		j, err := getJobTx(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if err := syncTrainStateTx(ctx, tx, j); err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, j := range out {
		s.hub.Publish(j)
	}
	return out, nil
}

// ExpireResults je retence výsledků: hotové rendery starší než before
// přijdou o PNG. Vrací cesty, které má volající smazat z disku.
func (s *Store) ExpireResults(ctx context.Context, before time.Time) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	rows, err := tx.QueryContext(ctx, `SELECT result_path FROM jobs WHERE type = 'render' AND status = 'done'
		AND result_expired = 0 AND finished_at < ?`, before.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("výsledky k retenci: %w", err)
	}
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close() //nolint:errcheck
			return nil, err
		}
		if p != "" {
			paths = append(paths, p)
		}
	}
	rows.Close() //nolint:errcheck

	now := s.ms()
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET result_expired = 1, result_path = '' WHERE type = 'render'
		AND status = 'done' AND result_expired = 0 AND finished_at < ?`, before.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("retence výsledků: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		if err := auditTx(ctx, tx, now, "", "retention.renders", "", fmt.Sprintf("expired=%d", n)); err != nil {
			return nil, err
		}
	}
	return paths, tx.Commit()
}
