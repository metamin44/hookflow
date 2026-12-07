// Package session implements opaque PostgreSQL-backed human sessions:
// 256-bit high-entropy token generation, SHA-256 token hashing, bounded active
// sessions per user, throttled sliding idle expiry, and immediate revocation.
package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Token shape constants cleanly separated from machine API keys.
const (
	TokenPrefix = "hfsess_"
	TokenBytes  = 32
	tokenEncLen = 43
	TokenLength = len(TokenPrefix) + tokenEncLen

	DefaultIdleTTL          = 24 * time.Hour
	DefaultAbsoluteTTL      = 7 * 24 * time.Hour
	DefaultMaxActivePerUser = 10
)

// Domain errors (never contain raw tokens or token hashes).
var (
	ErrNotFound     = errors.New("session not found")
	ErrInvalidToken = errors.New("session token is invalid")
)

// Record is one persisted user_sessions row.
type Record struct {
	ID                   string
	UserID               string
	ActiveOrganizationID *string
	TokenHash            []byte
	IP                   *string
	UserAgent            *string
	CreatedAt            time.Time
	LastSeenAt           time.Time
	IdleExpiresAt        time.Time
	AbsoluteExpiresAt    time.Time
	RevokedAt            *time.Time
}

// Metadata is the safe projection returned to users listing their sessions.
// It intentionally omits TokenHash.
type Metadata struct {
	ID                   string     `json:"id"`
	ActiveOrganizationID *string    `json:"active_organization_id,omitempty"`
	IP                   *string    `json:"ip,omitempty"`
	UserAgent            *string    `json:"user_agent,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	LastSeenAt           time.Time  `json:"last_seen_at"`
	IdleExpiresAt        time.Time  `json:"idle_expires_at"`
	AbsoluteExpiresAt    time.Time  `json:"absolute_expires_at"`
	Current              bool       `json:"current"`
	RevokedAt            *time.Time `json:"revoked_at,omitempty"`
}

// Metadata converts Record into a safe external projection.
func (r Record) Metadata(currentSessionID string) Metadata {
	return Metadata{
		ID:                   r.ID,
		ActiveOrganizationID: r.ActiveOrganizationID,
		IP:                   r.IP,
		UserAgent:            r.UserAgent,
		CreatedAt:            r.CreatedAt.UTC(),
		LastSeenAt:           r.LastSeenAt.UTC(),
		IdleExpiresAt:        r.IdleExpiresAt.UTC(),
		AbsoluteExpiresAt:    r.AbsoluteExpiresAt.UTC(),
		Current:              currentSessionID != "" && r.ID == currentSessionID,
		RevokedAt:            r.RevokedAt,
	}
}

// AuthRecord joins session state with owning user authentication attributes.
type AuthRecord struct {
	Record
	UserEmail  string
	UserName   string
	UserStatus string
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

// Generate returns a cryptographically random opaque session token and its
// 32-byte SHA-256 digest.
func Generate(reader io.Reader) (rawToken string, hash []byte, err error) {
	if reader == nil {
		reader = rand.Reader
	}
	payload := make([]byte, TokenBytes)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return "", nil, fmt.Errorf("generate session token: %w", err)
	}
	rawToken = TokenPrefix + base64.RawURLEncoding.EncodeToString(payload)
	sum := sha256.Sum256([]byte(rawToken))
	return rawToken, sum[:], nil
}

// ValidateToken verifies the structural format of rawToken and returns its
// canonical 32-byte SHA-256 hash without touching the database.
func ValidateToken(rawToken string) ([]byte, error) {
	if len(rawToken) != TokenLength || !strings.HasPrefix(rawToken, TokenPrefix) {
		return nil, ErrInvalidToken
	}
	body := rawToken[len(TokenPrefix):]
	for i := 0; i < len(body); i++ {
		b := body[i]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
			b == '-' || b == '_' {
			continue
		}
		return nil, ErrInvalidToken
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(body)
	if err != nil || len(decoded) != TokenBytes {
		return nil, ErrInvalidToken
	}
	if base64.RawURLEncoding.EncodeToString(decoded) != body {
		return nil, ErrInvalidToken
	}
	sum := sha256.Sum256([]byte(rawToken))
	return sum[:], nil
}

const sessionColumns = `s.id::text, s.user_id::text, s.active_organization_id::text,
	host(s.ip), s.user_agent, s.created_at, s.last_seen_at,
	s.idle_expires_at, s.absolute_expires_at, s.revoked_at`

func scanRecord(row pgx.Row) (Record, error) {
	var r Record
	err := row.Scan(
		&r.ID, &r.UserID, &r.ActiveOrganizationID,
		&r.IP, &r.UserAgent, &r.CreatedAt, &r.LastSeenAt,
		&r.IdleExpiresAt, &r.AbsoluteExpiresAt, &r.RevokedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	return r, nil
}

// Insert stores a new human session row inside q.
func Insert(ctx context.Context, q Querier, record Record) (Record, error) {
	const stmt = `INSERT INTO user_sessions AS s
		(id, user_id, active_organization_id, token_hash, ip, user_agent, idle_expires_at, absolute_expires_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5::inet, $6, $7, $8)
		RETURNING ` + sessionColumns
	out, err := scanRecord(q.QueryRow(ctx, stmt,
		record.ID, record.UserID, record.ActiveOrganizationID, record.TokenHash,
		record.IP, record.UserAgent, record.IdleExpiresAt.UTC(), record.AbsoluteExpiresAt.UTC(),
	))
	if err != nil {
		return Record{}, fmt.Errorf("insert session: %w", err)
	}
	return out, nil
}

// FindForAuthByHash loads session and user state for cookie authentication.
func FindForAuthByHash(ctx context.Context, q Querier, tokenHash []byte) (AuthRecord, error) {
	const query = `SELECT ` + sessionColumns + `, u.email, u.name, u.status
		FROM user_sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1`
	var out AuthRecord
	err := q.QueryRow(ctx, query, tokenHash).Scan(
		&out.ID, &out.UserID, &out.ActiveOrganizationID,
		&out.IP, &out.UserAgent, &out.CreatedAt, &out.LastSeenAt,
		&out.IdleExpiresAt, &out.AbsoluteExpiresAt, &out.RevokedAt,
		&out.UserEmail, &out.UserName, &out.UserStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthRecord{}, ErrNotFound
	}
	if err != nil {
		return AuthRecord{}, fmt.Errorf("load session by hash: %w", err)
	}
	return out, nil
}

// ListActiveByUser lists active, non-expired sessions owned by userID newest first.
func ListActiveByUser(ctx context.Context, q Querier, userID string, now time.Time) ([]Record, error) {
	const query = `SELECT ` + sessionColumns + `
		FROM user_sessions s
		WHERE s.user_id = $1::uuid
		  AND s.revoked_at IS NULL
		  AND s.idle_expires_at > $2::timestamptz
		  AND s.absolute_expires_at > $2::timestamptz
		ORDER BY s.created_at DESC, s.id DESC`
	rows, err := q.Query(ctx, query, userID, now.UTC())
	if err != nil {
		return nil, fmt.Errorf("list active sessions: %w", err)
	}
	defer rows.Close()
	var list []Record
	for rows.Next() {
		var r Record
		if err := rows.Scan(
			&r.ID, &r.UserID, &r.ActiveOrganizationID,
			&r.IP, &r.UserAgent, &r.CreatedAt, &r.LastSeenAt,
			&r.IdleExpiresAt, &r.AbsoluteExpiresAt, &r.RevokedAt,
		); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sessions: %w", err)
	}
	return list, nil
}

// DBNow returns the current PostgreSQL transaction timestamp in UTC so callers
// creating sessions align expiry bounds directly with created_at = now().
func DBNow(ctx context.Context, q Querier) (time.Time, error) {
	var now time.Time
	if err := q.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("sample session database time: %w", err)
	}
	return now.UTC(), nil
}

// RevokeByID revokes a single session owned by userID inside q.
func RevokeByID(ctx context.Context, q Querier, userID, sessionID string) (bool, error) {
	const stmt = `UPDATE user_sessions
		SET revoked_at = COALESCE(revoked_at, now())
		WHERE user_id = $1::uuid AND id = $2::uuid
		RETURNING id::text`
	var out string
	err := q.QueryRow(ctx, stmt, userID, sessionID).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("revoke session: %w", err)
	}
	return true, nil
}

// RevokeLiveByID strictly revokes an active, unrevoked, unexpired session
// owned by userID inside q. Returns ErrNotFound if already revoked, expired, or absent.
func RevokeLiveByID(ctx context.Context, q Querier, userID, sessionID string) (bool, error) {
	const stmt = `UPDATE user_sessions
		SET revoked_at = now()
		WHERE user_id = $1::uuid
		  AND id = $2::uuid
		  AND revoked_at IS NULL
		  AND idle_expires_at > now()
		  AND absolute_expires_at > now()
		RETURNING id::text`
	var out string
	err := q.QueryRow(ctx, stmt, userID, sessionID).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("revoke live session: %w", err)
	}
	return true, nil
}

// RevokeAllByUser immediately revokes all unrevoked sessions for userID.
func RevokeAllByUser(ctx context.Context, exec Execer, userID string) error {
	const stmt = `UPDATE user_sessions
		SET revoked_at = now()
		WHERE user_id = $1::uuid AND revoked_at IS NULL`
	if _, err := exec.Exec(ctx, stmt, userID); err != nil {
		return fmt.Errorf("revoke all user sessions: %w", err)
	}
	return nil
}

// RevokeAllExcept immediately revokes every active session of userID except keepSessionID.
func RevokeAllExcept(ctx context.Context, exec Execer, userID, keepSessionID string) error {
	const stmt = `UPDATE user_sessions
		SET revoked_at = now()
		WHERE user_id = $1::uuid AND id <> $2::uuid AND revoked_at IS NULL`
	if _, err := exec.Exec(ctx, stmt, userID, keepSessionID); err != nil {
		return fmt.Errorf("revoke other user sessions: %w", err)
	}
	return nil
}

// ClearActiveOrganization clears active_organization_id across sessions of
// userID that currently point to organizationID (called on membership removal).
func ClearActiveOrganization(ctx context.Context, exec Execer, userID, organizationID string) error {
	const stmt = `UPDATE user_sessions
		SET active_organization_id = NULL
		WHERE user_id = $1::uuid
		  AND active_organization_id = $2::uuid
		  AND revoked_at IS NULL`
	if _, err := exec.Exec(ctx, stmt, userID, organizationID); err != nil {
		return fmt.Errorf("clear session active organization: %w", err)
	}
	return nil
}

// TouchLastSeen updates last_seen_at and slides idle_expires_at (capped at
// absolute_expires_at) when last_seen_at is older than minInterval.
func TouchLastSeen(ctx context.Context, exec Execer, sessionID string, minInterval, idleTTL time.Duration) error {
	if exec == nil {
		return nil
	}
	guardSecs := minInterval.Seconds()
	if guardSecs < 0 {
		guardSecs = 0
	}
	idleSecs := idleTTL.Seconds()
	if idleSecs <= 0 {
		idleSecs = DefaultIdleTTL.Seconds()
	}
	const stmt = `UPDATE user_sessions
		SET last_seen_at = now(),
		    idle_expires_at = LEAST(absolute_expires_at, now() + make_interval(secs => $3::double precision))
		WHERE id = $1::uuid
		  AND revoked_at IS NULL
		  AND idle_expires_at > now()
		  AND absolute_expires_at > now()
		  AND (last_seen_at IS NULL OR last_seen_at < now() - make_interval(secs => $2::double precision))`
	if _, err := exec.Exec(ctx, stmt, sessionID, guardSecs, idleSecs); err != nil {
		return fmt.Errorf("touch session last_seen_at: %w", err)
	}
	return nil
}

// RevokeExcessOldest enforces a bounded active-session ceiling per user by
// revoking the oldest live sessions beyond maxActive (ordered oldest first).
func RevokeExcessOldest(ctx context.Context, exec Execer, userID string, maxActive int, now time.Time) error {
	if exec == nil || maxActive <= 0 {
		return nil
	}
	const stmt = `UPDATE user_sessions
		SET revoked_at = now()
		WHERE id IN (
			SELECT id
			FROM user_sessions
			WHERE user_id = $1::uuid
			  AND revoked_at IS NULL
			  AND idle_expires_at > $2::timestamptz
			  AND absolute_expires_at > $2::timestamptz
			ORDER BY created_at DESC, id DESC
			OFFSET $3
		)`
	if _, err := exec.Exec(ctx, stmt, userID, now.UTC(), maxActive); err != nil {
		return fmt.Errorf("enforce max active sessions: %w", err)
	}
	return nil
}
