package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// CreateDevice založí zařízení a vrátí jeho id a token. Token se ukládá
// jen jako SHA-256 — z databáze se zpátky získat nedá.
func (s *Store) CreateDevice(ctx context.Context) (id, token string, err error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", fmt.Errorf("náhodný token: %w", err)
	}
	token = base64.RawURLEncoding.EncodeToString(raw[:])
	id = uuid.NewString()

	_, err = s.db.ExecContext(ctx, `INSERT INTO devices (id, token_hash, created_at) VALUES (?, ?, ?)`,
		id, hashToken(token), s.ms())
	if err != nil {
		return "", "", fmt.Errorf("založení zařízení: %w", err)
	}
	return id, token, nil
}

// DeviceByToken najde zařízení podle tokenu. Neznámý token = ErrNotFound.
func (s *Store) DeviceByToken(ctx context.Context, token string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM devices WHERE token_hash = ?`, hashToken(token)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("hledání zařízení: %w", err)
	}
	return id, nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Consent je záznam souhlasu z obrazovky před prvním uploadem.
type Consent struct {
	Version string
	Adult   bool
	OwnFace bool
}

// AddConsent zapíše souhlas. Historie se nepřepisuje — každá verze
// textu souhlasu je samostatný řádek.
func (s *Store) AddConsent(ctx context.Context, deviceID string, c Consent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	now := s.ms()
	if _, err := tx.ExecContext(ctx, `INSERT INTO consents (device_id, version, adult, own_face, created_at) VALUES (?, ?, ?, ?, ?)`,
		deviceID, c.Version, c.Adult, c.OwnFace, now); err != nil {
		return fmt.Errorf("zápis souhlasu: %w", err)
	}
	if err := auditTx(ctx, tx, now, deviceID, "consent", c.Version, ""); err != nil {
		return err
	}
	return tx.Commit()
}

// HasConsent říká, jestli zařízení potvrdilo 18+ i vlastní obličej.
func (s *Store) HasConsent(ctx context.Context, deviceID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM consents WHERE device_id = ? AND adult = 1 AND own_face = 1`,
		deviceID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("kontrola souhlasu: %w", err)
	}
	return n > 0, nil
}
