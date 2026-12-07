package apikey

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrNotFound reports a missing api_keys row.
var ErrNotFound = errors.New("api key not found")

// Record is one api_keys row for persistence and authentication. It never
// contains a raw token; SecretHash is Argon2id verifier material that must not
// cross operator-facing boundaries. Use Metadata for operator output.
type Record struct {
	ID              string
	OrganizationID  string
	Name            string
	KeyPrefix       string
	SecretHash      string
	HashAlgorithm   string
	Scopes          []string
	LastUsedAt      *time.Time
	ExpiresAt       *time.Time
	RevokedAt       *time.Time
	CreatedByUserID *string
	RevokedByUserID *string
	CreatedAt       time.Time
}

// Metadata is the operator-facing view of an API key. It intentionally does
// not embed Record and has no field for the raw token, salt, or PHC verifier.
type Metadata struct {
	ID              string
	OrganizationID  string
	Name            string
	KeyPrefix       string
	HashAlgorithm   string
	Scopes          []string
	LastUsedAt      *time.Time
	ExpiresAt       *time.Time
	RevokedAt       *time.Time
	CreatedByUserID *string
	RevokedByUserID *string
	CreatedAt       time.Time
}

// Metadata copies the non-secret fields of a stored record.
func (r Record) Metadata() Metadata {
	return Metadata{
		ID:              r.ID,
		OrganizationID:  r.OrganizationID,
		Name:            r.Name,
		KeyPrefix:       r.KeyPrefix,
		HashAlgorithm:   r.HashAlgorithm,
		Scopes:          r.Scopes,
		LastUsedAt:      r.LastUsedAt,
		ExpiresAt:       r.ExpiresAt,
		RevokedAt:       r.RevokedAt,
		CreatedByUserID: r.CreatedByUserID,
		RevokedByUserID: r.RevokedByUserID,
		CreatedAt:       r.CreatedAt,
	}
}

// AuthRecord couples the key row with the owning organization's status so the
// authentication path needs one query.
type AuthRecord struct {
	Record
	OrganizationStatus string
}

// Querier is satisfied by both pgxpool.Pool and pgx.Tx.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Execer is the optional write surface satisfied by *pgxpool.Pool and pgx.Tx
// for best-effort last_used_at updates.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// TouchLastUsed records last_used_at on an API key when it is unset or older
// than minInterval. The database-side time guard remains authoritative across
// multiple replicas even when each process maintains its own in-memory throttle.
func TouchLastUsed(ctx context.Context, exec Execer, organizationID, keyID string, minInterval time.Duration) error {
	if exec == nil {
		return nil
	}
	secs := minInterval.Seconds()
	if secs < 0 {
		secs = 0
	}
	const statement = `UPDATE api_keys
		SET last_used_at = now()
		WHERE organization_id = $1::uuid
		  AND id = $2::uuid
		  AND (last_used_at IS NULL OR last_used_at < now() - make_interval(secs => $3::double precision))`
	if _, err := exec.Exec(ctx, statement, organizationID, keyID, secs); err != nil {
		return fmt.Errorf("touch api key last_used_at: %w", err)
	}
	return nil
}

// selectColumns is the authentication/persistence projection. It includes the
// verifier and must only feed Record or AuthRecord.
const selectColumns = `k.id::text, k.organization_id::text, k.name, k.key_prefix,
	k.secret_hash, k.hash_algorithm, k.scopes, k.last_used_at, k.expires_at,
	k.revoked_at, k.created_by_user_id::text, k.revoked_by_user_id::text, k.created_at`

// metadataColumns is the operator-facing projection. It must never include
// k.secret_hash (or any other authentication material).
const metadataColumns = `k.id::text, k.organization_id::text, k.name, k.key_prefix,
	k.hash_algorithm, k.scopes, k.last_used_at, k.expires_at,
	k.revoked_at, k.created_by_user_id::text, k.revoked_by_user_id::text, k.created_at`

// FindForAuth looks up the live-or-revoked row by prefix. Revoked and expired
// rows are deliberately returned so the caller still performs one verifier
// derivation before rejecting.
func FindForAuth(ctx context.Context, q Querier, prefix string) (AuthRecord, error) {
	const query = `SELECT ` + selectColumns + `, o.status
		FROM api_keys k
		JOIN organizations o ON o.id = k.organization_id
		WHERE k.key_prefix = $1`
	var record AuthRecord
	err := q.QueryRow(ctx, query, prefix).Scan(
		&record.ID, &record.OrganizationID, &record.Name, &record.KeyPrefix,
		&record.SecretHash, &record.HashAlgorithm, &record.Scopes,
		&record.LastUsedAt, &record.ExpiresAt, &record.RevokedAt,
		&record.CreatedByUserID, &record.RevokedByUserID, &record.CreatedAt,
		&record.OrganizationStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthRecord{}, ErrNotFound
	}
	if err != nil {
		return AuthRecord{}, fmt.Errorf("look up api key: %w", err)
	}
	return record, nil
}

// Insert writes one api_keys row inside the caller's transaction and returns
// the database-generated created_at value.
func Insert(ctx context.Context, q Querier, record Record) (time.Time, error) {
	const statement = `INSERT INTO api_keys
		(id, organization_id, name, key_prefix, secret_hash, hash_algorithm, scopes, expires_at, created_by_user_id)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9::uuid)
		RETURNING id, created_at`
	var inserted string
	var createdAt time.Time
	if err := q.QueryRow(ctx, statement,
		record.ID, record.OrganizationID, record.Name, record.KeyPrefix,
		record.SecretHash, record.HashAlgorithm, record.Scopes, record.ExpiresAt,
		record.CreatedByUserID,
	).Scan(&inserted, &createdAt); err != nil {
		return time.Time{}, fmt.Errorf("insert api key: %w", err)
	}
	return createdAt, nil
}

// List returns the organization's keys, newest first. Revoked keys stay
// visible. The query and scan are metadata-only; verifier material never enters
// this result.
func List(ctx context.Context, q Querier, organizationID string) ([]Metadata, error) {
	const query = `SELECT ` + metadataColumns + `
		FROM api_keys k
		WHERE k.organization_id = $1::uuid
		ORDER BY k.created_at DESC, k.id DESC`
	rows, err := q.Query(ctx, query, organizationID)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()
	records := make([]Metadata, 0, 8)
	for rows.Next() {
		var record Metadata
		if err := rows.Scan(
			&record.ID, &record.OrganizationID, &record.Name, &record.KeyPrefix,
			&record.HashAlgorithm, &record.Scopes,
			&record.LastUsedAt, &record.ExpiresAt, &record.RevokedAt,
			&record.CreatedByUserID, &record.RevokedByUserID, &record.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	return records, nil
}

// Revoke marks a live key revoked without setting a human revoker ID.
func Revoke(ctx context.Context, q Querier, organizationID, keyID string) (Metadata, bool, error) {
	return RevokeByUser(ctx, q, organizationID, keyID, nil)
}

// RevokeByUser marks a live key revoked, recording optional human
// revokedByUserID only on the initial transition from unrevoked to revoked.
func RevokeByUser(ctx context.Context, q Querier, organizationID, keyID string, revokedByUserID *string) (Metadata, bool, error) {
	const statement = `UPDATE api_keys k
		SET revoked_at = now(), revoked_by_user_id = $3::uuid, updated_at = now()
		WHERE organization_id = $1::uuid AND id = $2::uuid AND revoked_at IS NULL
		RETURNING ` + metadataColumns
	var record Metadata
	err := q.QueryRow(ctx, statement, organizationID, keyID, revokedByUserID).Scan(
		&record.ID, &record.OrganizationID, &record.Name, &record.KeyPrefix,
		&record.HashAlgorithm, &record.Scopes,
		&record.LastUsedAt, &record.ExpiresAt, &record.RevokedAt,
		&record.CreatedByUserID, &record.RevokedByUserID, &record.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		existing, getErr := get(ctx, q, organizationID, keyID)
		if getErr != nil {
			return Metadata{}, false, getErr
		}
		return existing, false, nil
	}
	if err != nil {
		return Metadata{}, false, fmt.Errorf("revoke api key: %w", err)
	}
	return record, true, nil
}

// GetMetadata loads one API key's safe metadata within organizationID.
func GetMetadata(ctx context.Context, q Querier, organizationID, keyID string) (Metadata, error) {
	return get(ctx, q, organizationID, keyID)
}

// CountActive returns the number of non-revoked, unexpired API keys belonging
// to organizationID. Callers enforcing MaxActivePerOrganization run this
// inside the organization lock transaction.
func CountActive(ctx context.Context, q Querier, organizationID string) (int, error) {
	const query = `SELECT count(*)
		FROM api_keys k
		WHERE k.organization_id = $1::uuid
		  AND k.revoked_at IS NULL
		  AND (k.expires_at IS NULL OR k.expires_at > clock_timestamp())`
	var count int
	if err := q.QueryRow(ctx, query, organizationID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active api keys: %w", err)
	}
	return count, nil
}

// ListPage returns one keyset-paginated slice of API key metadata ordered
// newest-first by (created_at DESC, id DESC). statusFilter may be "", "all",
// "active", or "revoked".
func ListPage(ctx context.Context, q Querier, organizationID, statusFilter string, afterTime *time.Time, afterID string, pageSize int) ([]Metadata, bool, error) {
	if pageSize <= 0 {
		return nil, false, errors.New("list api keys: pageSize must be positive")
	}
	query := `SELECT ` + metadataColumns + `
		FROM api_keys k
		WHERE k.organization_id = $1::uuid`
	args := []any{organizationID}
	switch statusFilter {
	case "active":
		query += ` AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())`
	case "revoked":
		query += ` AND k.revoked_at IS NOT NULL`
	case "", "all":
	default:
		return nil, false, fmt.Errorf("list api keys: unsupported status filter %q", statusFilter)
	}
	if afterTime != nil {
		query += fmt.Sprintf(` AND (k.created_at, k.id) < ($%d::timestamptz, $%d::uuid)`, len(args)+1, len(args)+2)
		args = append(args, afterTime.UTC(), afterID)
	}
	query += fmt.Sprintf(` ORDER BY k.created_at DESC, k.id DESC LIMIT $%d`, len(args)+1)
	args = append(args, pageSize+1)

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("list api keys page: %w", err)
	}
	defer rows.Close()

	records := make([]Metadata, 0, pageSize+1)
	for rows.Next() {
		var record Metadata
		if err := rows.Scan(
			&record.ID, &record.OrganizationID, &record.Name, &record.KeyPrefix,
			&record.HashAlgorithm, &record.Scopes,
			&record.LastUsedAt, &record.ExpiresAt, &record.RevokedAt,
			&record.CreatedByUserID, &record.RevokedByUserID, &record.CreatedAt,
		); err != nil {
			return nil, false, fmt.Errorf("scan api key: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("list api keys page: %w", err)
	}
	hasMore := len(records) > pageSize
	if hasMore {
		records = records[:pageSize]
	}
	return records, hasMore, nil
}

func get(ctx context.Context, q Querier, organizationID, keyID string) (Metadata, error) {
	const query = `SELECT ` + metadataColumns + `
		FROM api_keys k
		WHERE k.organization_id = $1::uuid AND k.id = $2::uuid`
	var record Metadata
	err := q.QueryRow(ctx, query, organizationID, keyID).Scan(
		&record.ID, &record.OrganizationID, &record.Name, &record.KeyPrefix,
		&record.HashAlgorithm, &record.Scopes,
		&record.LastUsedAt, &record.ExpiresAt, &record.RevokedAt,
		&record.CreatedByUserID, &record.RevokedByUserID, &record.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Metadata{}, ErrNotFound
	}
	if err != nil {
		return Metadata{}, fmt.Errorf("load api key: %w", err)
	}
	return record, nil
}
