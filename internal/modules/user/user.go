// Package user owns human user identity persistence, validation, and global
// authentication security events (user_security_events).
package user

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Approved users.status values (0001_users.up.sql).
const (
	StatusInvited  = "invited"
	StatusActive   = "active"
	StatusDisabled = "disabled"
)

// Approved user_security_events.outcome values (0019_phase16e_human_identity_and_sessions.up.sql).
const (
	OutcomeSuccess = "success"
	OutcomeFailure = "failure"
	OutcomeBlocked = "blocked"
)

// Input bounds matching PostgreSQL schema constraints and Argon2id limits.
const (
	MinEmailLength    = 3
	MaxEmailLength    = 254
	MinNameLength     = 1
	MaxNameLength     = 100
	MinPasswordLength = 12
	MaxPasswordLength = 128
)

// Domain errors (never carry credentials or hashes).
var (
	ErrNotFound        = errors.New("user not found")
	ErrEmailConflict   = errors.New("a user with this email already exists")
	ErrInvalidEmail    = errors.New("email is invalid")
	ErrInvalidName     = errors.New("name must be 1 to 100 characters without control characters")
	ErrInvalidPassword = errors.New("password must be 12 to 128 bytes without control characters")
	ErrInvalidStatus   = errors.New("user status must be active, invited, or disabled")
)

// Record is one persisted users row. PasswordHash is verifier material and must
// not be serialized into API responses.
type Record struct {
	ID                string
	Email             string
	Name              string
	PasswordHash      *string
	PasswordUpdatedAt *time.Time
	Status            string
	MFAEnabled        bool
	LastLoginAt       *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// Profile is the safe human-facing user projection without password hashes.
type Profile struct {
	ID         string     `json:"id"`
	Email      string     `json:"email"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	MFAEnabled bool       `json:"mfa_enabled"`
	CreatedAt  time.Time  `json:"created_at"`
	LastLogin  *time.Time `json:"last_login_at,omitempty"`
}

// Profile converts Record into a safe external projection.
func (r Record) Profile() Profile {
	return Profile{
		ID:         r.ID,
		Email:      r.Email,
		Name:       r.Name,
		Status:     r.Status,
		MFAEnabled: r.MFAEnabled,
		CreatedAt:  r.CreatedAt.UTC(),
		LastLogin:  r.LastLoginAt,
	}
}

// SecurityEvent records a global/non-organization-scoped human authentication
// security event in user_security_events.
type SecurityEvent struct {
	ID        string
	UserID    *string
	EventType string
	Outcome   string
	IP        *string
	UserAgent *string
	Metadata  map[string]any
}

// Querier is satisfied by pgxpool.Pool and pgx.Tx.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Execer is satisfied by pgxpool.Pool and pgx.Tx.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// NormalizeEmail trims surrounding ASCII spaces and lowercases the address.
func NormalizeEmail(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// ValidateEmail normalizes and validates an email address against safe syntax
// and schema byte/rune constraints.
func ValidateEmail(raw string) (string, error) {
	norm := NormalizeEmail(raw)
	if len(norm) < MinEmailLength || len(norm) > MaxEmailLength || !utf8.ValidString(norm) {
		return "", ErrInvalidEmail
	}
	if strings.ContainsAny(norm, " \t\r\n<>\"'\\") || hasControlRune(norm) {
		return "", ErrInvalidEmail
	}
	parsed, err := mail.ParseAddress(norm)
	if err != nil || parsed.Address != norm {
		return "", ErrInvalidEmail
	}
	at := strings.IndexByte(norm, '@')
	if at <= 0 || at == len(norm)-1 || !strings.Contains(norm[at+1:], ".") {
		return "", ErrInvalidEmail
	}
	return norm, nil
}

// ValidateName trims and validates a user's display name.
func ValidateName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !utf8.ValidString(trimmed) || hasControlRune(trimmed) {
		return "", ErrInvalidName
	}
	n := utf8.RuneCountInString(trimmed)
	if n < MinNameLength || n > MaxNameLength {
		return "", ErrInvalidName
	}
	return trimmed, nil
}

// ValidatePassword checks plaintext password length and character hygiene before
// expensive Argon2id hashing/verification.
func ValidatePassword(raw string) error {
	if len(raw) < MinPasswordLength || len(raw) > MaxPasswordLength {
		return ErrInvalidPassword
	}
	if !utf8.ValidString(raw) || strings.TrimSpace(raw) == "" {
		return ErrInvalidPassword
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return ErrInvalidPassword
		}
	}
	return nil
}

func hasControlRune(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

const userColumns = `id::text, email, name, password_hash, password_updated_at,
	status, mfa_enabled, last_login_at, created_at, updated_at`

func scanRecord(row pgx.Row) (Record, error) {
	var r Record
	err := row.Scan(
		&r.ID, &r.Email, &r.Name, &r.PasswordHash, &r.PasswordUpdatedAt,
		&r.Status, &r.MFAEnabled, &r.LastLoginAt, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	return r, nil
}

// FindByEmail looks up a user case-insensitively by normalized email.
func FindByEmail(ctx context.Context, q Querier, email string) (Record, error) {
	const query = `SELECT ` + userColumns + ` FROM users WHERE lower(email) = $1`
	r, err := scanRecord(q.QueryRow(ctx, query, NormalizeEmail(email)))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Record{}, fmt.Errorf("find user by email: %w", err)
	}
	return r, err
}

// FindByID loads a user by primary key.
func FindByID(ctx context.Context, q Querier, userID string) (Record, error) {
	const query = `SELECT ` + userColumns + ` FROM users WHERE id = $1::uuid`
	r, err := scanRecord(q.QueryRow(ctx, query, userID))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Record{}, fmt.Errorf("find user by id: %w", err)
	}
	return r, err
}

// FindByIDForUpdate locks and loads a user row for transactional non-key update.
// Uses FOR NO KEY UPDATE to serialize concurrent user updates while remaining
// compatible with PostgreSQL foreign-key FOR KEY SHARE locks (e.g. user_security_events).
func FindByIDForUpdate(ctx context.Context, q Querier, userID string) (Record, error) {
	const query = `SELECT ` + userColumns + ` FROM users WHERE id = $1::uuid FOR NO KEY UPDATE`
	r, err := scanRecord(q.QueryRow(ctx, query, userID))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Record{}, fmt.Errorf("lock user by id: %w", err)
	}
	return r, err
}

// FindByEmailForUpdate locks and loads a user row by normalized email for
// transactional non-key update. Uses FOR NO KEY UPDATE to serialize concurrent
// user updates while remaining compatible with foreign-key FOR KEY SHARE locks.
func FindByEmailForUpdate(ctx context.Context, q Querier, email string) (Record, error) {
	const query = `SELECT ` + userColumns + ` FROM users WHERE lower(email) = $1 FOR NO KEY UPDATE`
	r, err := scanRecord(q.QueryRow(ctx, query, NormalizeEmail(email)))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Record{}, fmt.Errorf("lock user by email: %w", err)
	}
	return r, err
}

// Insert persists a new user row inside the caller's transaction.
func Insert(ctx context.Context, q Querier, record Record) (Record, error) {
	const stmt = `INSERT INTO users (id, email, name, password_hash, password_updated_at, status, mfa_enabled)
		VALUES ($1::uuid, $2, $3, $4::text, CASE WHEN $4::text IS NULL THEN NULL ELSE now() END, $5, $6)
		RETURNING ` + userColumns
	inserted, err := scanRecord(q.QueryRow(ctx, stmt,
		record.ID, NormalizeEmail(record.Email), record.Name, record.PasswordHash, record.Status, record.MFAEnabled,
	))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Record{}, ErrEmailConflict
		}
		return Record{}, fmt.Errorf("insert user: %w", err)
	}
	return inserted, nil
}

// UpdatePassword updates a user's password hash and optionally activates an invited/disabled account.
func UpdatePassword(ctx context.Context, q Querier, userID, passwordHash string, newStatus *string) (Record, error) {
	const stmt = `UPDATE users
		SET password_hash = $2,
		    password_updated_at = now(),
		    status = COALESCE($3, status),
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING ` + userColumns
	updated, err := scanRecord(q.QueryRow(ctx, stmt, userID, passwordHash, newStatus))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Record{}, fmt.Errorf("update user password: %w", err)
	}
	return updated, err
}

// UpdateStatus sets a user's status ('invited', 'active', 'disabled').
func UpdateStatus(ctx context.Context, q Querier, userID, status string) (Record, error) {
	switch status {
	case StatusInvited, StatusActive, StatusDisabled:
	default:
		return Record{}, ErrInvalidStatus
	}
	const stmt = `UPDATE users SET status = $2, updated_at = now() WHERE id = $1::uuid RETURNING ` + userColumns
	updated, err := scanRecord(q.QueryRow(ctx, stmt, userID, status))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Record{}, fmt.Errorf("update user status: %w", err)
	}
	return updated, err
}

// TouchLastLogin records the latest successful interactive login timestamp.
func TouchLastLogin(ctx context.Context, exec Execer, userID string) error {
	if exec == nil {
		return nil
	}
	const stmt = `UPDATE users SET last_login_at = now(), updated_at = now() WHERE id = $1::uuid`
	if _, err := exec.Exec(ctx, stmt, userID); err != nil {
		return fmt.Errorf("touch user last_login_at: %w", err)
	}
	return nil
}

// InsertSecurityEvent persists one row in user_security_events inside q.
func InsertSecurityEvent(ctx context.Context, q Querier, event SecurityEvent) error {
	meta := event.Metadata
	if meta == nil {
		meta = map[string]any{}
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("encode user security event metadata: %w", err)
	}
	const stmt = `INSERT INTO user_security_events
		(id, user_id, event_type, outcome, ip, user_agent, metadata)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5::inet, $6, $7::jsonb)
		RETURNING id::text`
	var idOut string
	if err := q.QueryRow(ctx, stmt,
		event.ID, event.UserID, event.EventType, event.Outcome, event.IP, event.UserAgent, encoded,
	).Scan(&idOut); err != nil {
		return fmt.Errorf("insert user security event: %w", err)
	}
	return nil
}
