// Package store je trvalé úložiště API: zařízení, souhlasy, identity,
// recepty, fronta jobů a audit. SQLite přes modernc.org/sqlite, takže
// binárka zůstává statická (CGO_ENABLED=0).
//
// Hodiny se injektují (Store.now), testy tak nezávisí na skutečném čase.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registruje driver "sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// ErrNotFound vrací všechno, co hledá záznam podle id. Cizí záznam
// (jiné zařízení) vypadá navenek stejně jako neexistující.
var ErrNotFound = errors.New("nenalezeno")

// ErrConflict znamená, že job už není v očekávaném stavu nebo ho drží
// jiný worker.
var ErrConflict = errors.New("job není v očekávaném stavu")

// Store drží spojení na databázi a in-process pub/sub pro SSE.
type Store struct {
	db  *sql.DB
	now func() time.Time
	hub *Hub
}

// Open otevře (případně založí) databázi a aplikuje migrace.
// now je zdroj času; produkce dává time.Now, testy pevné hodiny.
func Open(ctx context.Context, path string, now func() time.Time) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(1)")
	// BEGIN IMMEDIATE: souběžné zápisy se seřadí na zámku, místo aby
	// padaly při povýšení read → write transakce (claim jobu).
	q.Set("_txlock", "immediate")

	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("otevření sqlite: %w", err)
	}
	if path == ":memory:" {
		// Každé spojení by mělo vlastní paměťovou databázi.
		db.SetMaxOpenConns(1)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	if err := migrate(ctx, db, now); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, now: now, hub: NewHub()}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Hub vrátí pub/sub změn jobů.
func (s *Store) Hub() *Hub { return s.hub }

// migrate aplikuje chybějící migrace v pořadí podle čísla. Jen dopředu:
// aplikovaná migrace se už nikdy nemění ani nevrací.
func migrate(ctx context.Context, db *sql.DB, now func() time.Time) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("tabulka migrací: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("čtení migrací: %w", err)
	}
	type mig struct {
		version int
		name    string
	}
	var list []mig
	for _, e := range entries {
		num, _, ok := strings.Cut(e.Name(), "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil {
			return fmt.Errorf("migrace %s nemá číselný prefix", e.Name())
		}
		list = append(list, mig{v, e.Name()})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].version < list[j].version })

	for _, m := range list {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, m.version).Scan(&n); err != nil {
			return fmt.Errorf("stav migrace %s: %w", m.name, err)
		}
		if n > 0 {
			continue
		}
		body, err := migrationsFS.ReadFile("migrations/" + m.name)
		if err != nil {
			return fmt.Errorf("čtení migrace %s: %w", m.name, err)
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migrace %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
			m.version, m.name, now().UnixMilli()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("zápis migrace %s: %w", m.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migrace %s: %w", m.name, err)
		}
	}
	return nil
}

// Audit zapíše událost. Selhání auditu nesmí shodit operaci, kterou
// popisuje — proto jen vrací chybu a volající ji zaloguje.
func (s *Store) Audit(ctx context.Context, deviceID, action, subject, detail string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO audit (at, device_id, action, subject, detail) VALUES (?, ?, ?, ?, ?)`,
		s.ms(), deviceID, action, subject, detail)
	if err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}

func auditTx(ctx context.Context, tx *sql.Tx, at int64, deviceID, action, subject, detail string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit (at, device_id, action, subject, detail) VALUES (?, ?, ?, ?, ?)`,
		at, deviceID, action, subject, detail)
	if err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}

// Stats je souhrn pro /health a admin endpoint.
type Stats struct {
	Devices int            `json:"devices"`
	Faces   int            `json:"faces"`
	Queued  map[string]int `json:"queued"`
	Running map[string]int `json:"running"`
}

func (s *Store) Stats(ctx context.Context) (Stats, error) {
	st := Stats{Queued: map[string]int{}, Running: map[string]int{}}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM devices`).Scan(&st.Devices); err != nil {
		return st, fmt.Errorf("počet zařízení: %w", err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM faces`).Scan(&st.Faces); err != nil {
		return st, fmt.Errorf("počet identit: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT status, type, COUNT(*) FROM jobs
		WHERE status IN ('queued', 'running') GROUP BY status, type`)
	if err != nil {
		return st, fmt.Errorf("stav fronty: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var status, typ string
		var n int
		if err := rows.Scan(&status, &typ, &n); err != nil {
			return st, err
		}
		if status == string(StatusQueued) {
			st.Queued[typ] = n
		} else {
			st.Running[typ] = n
		}
	}
	return st, rows.Err()
}

func (s *Store) ms() int64 { return s.now().UnixMilli() }

func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v).UTC()
}
