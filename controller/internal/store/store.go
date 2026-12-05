// Package store keeps the controller's data in Postgres.
package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound           = errors.New("not found")
	ErrOrganizationExists = errors.New("an organization already exists")
)

// User is a dashboard account.
type User struct {
	ID             string
	OrganizationID string
	Email          string
	Role           string // owner, admin or seller
	PasswordHash   string
}

type Store struct {
	pool *pgxpool.Pool
}

// Open connects to the database at url.
func Open(ctx context.Context, url string) (*Store, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// normalizeEmail makes emails match whatever case they are typed in.
func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// CreateOrganization creates the organization and its first owner. The MVP
// has a single organization, so it fails with ErrOrganizationExists if there
// is one already.
func (s *Store) CreateOrganization(ctx context.Context, name, ownerEmail, passwordHash string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM organizations)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrOrganizationExists
	}
	var orgID string
	if err := tx.QueryRow(ctx, `INSERT INTO organizations (name) VALUES ($1) RETURNING id::text`, name).Scan(&orgID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO users (organization_id, email, password_hash, role) VALUES ($1::uuid, $2, $3, 'owner')`,
		orgID, normalizeEmail(ownerEmail), passwordHash); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const userColumns = `u.id::text, u.organization_id::text, u.email, u.role, u.password_hash`

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.OrganizationID, &u.Email, &u.Role, &u.PasswordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// UserByEmail returns the user with the given email, or ErrNotFound.
func (s *Store) UserByEmail(ctx context.Context, email string) (User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users u WHERE u.email = $1`, normalizeEmail(email)))
}

// StartUserSession records a dashboard login, and the login in the audit log,
// in one transaction.
func (s *Store) StartUserSession(ctx context.Context, userID string, tokenHash []byte, expires time.Time, ip string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO user_sessions (token_hash, user_id, expires_at) VALUES ($1, $2::uuid, $3)`,
		tokenHash, userID, expires); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_log (user_id, action, target, details)
		VALUES ($1::uuid, 'user.login', $2, jsonb_build_object('ip', $3::text))`, userID, "user:"+userID, ip); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SessionUser returns the user of a dashboard session that has not expired,
// or ErrNotFound.
func (s *Store) SessionUser(ctx context.Context, tokenHash []byte, now time.Time) (User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+`
		FROM user_sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.expires_at > $2`, tokenHash, now))
}
