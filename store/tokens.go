package store

import (
	"database/sql"
	"fmt"
	"time"
)

// Token levels for per-project API tokens. The global API token (Admin) is not
// stored here: it lives in the server config and is never a row.
const (
	LevelObserve = "observe"
	LevelChange  = "change"
)

// APIToken describes a per-project token. Only the SHA-256 of the secret is
// stored, so neither the secret nor its hash is ever part of this type.
type APIToken struct {
	ID         int64      `json:"id"`
	Project    string     `json:"project"`
	Level      string     `json:"level"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// CreateToken stores a token by its hash and returns its description.
func (s *Store) CreateToken(project, level, name, hash string) (*APIToken, error) {
	res, err := s.db.Exec(
		`INSERT INTO api_tokens (project, level, name, token_hash) VALUES (?, ?, ?, ?)`,
		project, level, name, hash,
	)
	if err != nil {
		return nil, fmt.Errorf("create token: %w", err)
	}
	id, _ := res.LastInsertId()
	return s.getToken(`id = ?`, id)
}

// TokenByHash resolves a presented token's hash; nil when unknown or revoked.
func (s *Store) TokenByHash(hash string) (*APIToken, error) {
	return s.getToken(`token_hash = ?`, hash)
}

func (s *Store) getToken(where string, arg interface{}) (*APIToken, error) {
	t := &APIToken{}
	var used sql.NullTime
	err := s.db.QueryRow(
		`SELECT id, project, level, name, created_at, last_used_at FROM api_tokens WHERE `+where, arg,
	).Scan(&t.ID, &t.Project, &t.Level, &t.Name, &t.CreatedAt, &used)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get token: %w", err)
	}
	if used.Valid {
		t.LastUsedAt = &used.Time
	}
	return t, nil
}

// ListTokens returns tokens, optionally only those of one project.
func (s *Store) ListTokens(project string) ([]APIToken, error) {
	q := `SELECT id, project, level, name, created_at, last_used_at FROM api_tokens`
	var args []interface{}
	if project != "" {
		q += ` WHERE project = ?`
		args = append(args, project)
	}
	rows, err := s.db.Query(q+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []APIToken{}
	for rows.Next() {
		var t APIToken
		var used sql.NullTime
		if err := rows.Scan(&t.ID, &t.Project, &t.Level, &t.Name, &t.CreatedAt, &used); err != nil {
			return nil, err
		}
		if used.Valid {
			t.LastUsedAt = &used.Time
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteToken revokes a token; false when the id does not exist.
func (s *Store) DeleteToken(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM api_tokens WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete token: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// TouchToken records a use. Callers ignore the error: it is bookkeeping.
func (s *Store) TouchToken(id int64) error {
	_, err := s.db.Exec(`UPDATE api_tokens SET last_used_at = CURRENT_TIMESTAMP WHERE id = ?`, id)
	return err
}
