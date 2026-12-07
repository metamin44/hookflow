// Package accesskeys implements the operator API-key lifecycle: create, list
// and revoke. It is the only place a raw API key is produced, and the caller
// (the CLI) prints it exactly once.
package accesskeys

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/organization"
	"github.com/metamin44/hookflow/internal/platform/id"
	"github.com/metamin44/hookflow/internal/platform/secrets"
)

// MaxNameLength mirrors chk_api_keys_name_len.
const MaxNameLength = 80

// MaxActivePerOrganization bounds live active API keys per tenant when
// enforced by HTTP management creation (OD-16D-4).
const MaxActivePerOrganization = 50

// Operator-facing errors. They are static and never carry key material.
var (
	ErrOrganizationNotFound    = errors.New("organization not found")
	ErrOrganizationSuspended   = errors.New("suspended organizations cannot create api keys")
	ErrOrganizationArchived    = errors.New("archived organizations reject api key changes")
	ErrKeyNotFound             = errors.New("api key not found")
	ErrNameConflict            = errors.New("an active api key with this name already exists")
	ErrPrefixCollision         = errors.New("api key prefix collision; retry the command")
	ErrInvalidName             = errors.New("api key name must be 1 to 80 characters without control characters")
	ErrInvalidScope            = apikey.ErrInvalidScope
	ErrMissingScopes           = errors.New("api key scopes are required")
	ErrScopeEscalation         = errors.New("requested scopes exceed caller permissions")
	ErrInvalidExpiry           = errors.New("api key expires_at must be in the future")
	ErrActiveKeyCap            = errors.New("organization has reached the active api key limit")
	ErrSelfRevocationForbidden = errors.New("an api key cannot revoke itself")
)

// AuditActor captures the audit provenance for CLI (`ActorService`) or HTTP
// (`ActorAPIKey`) callers.
type AuditActor struct {
	ActorType string
	ActorID   *string
	IP        *string
	UserAgent *string
}

// CreateOptions configures actor provenance and policy enforcement on API key
// creation.
type CreateOptions struct {
	Actor                 AuditActor
	CreatedByUserID       *string
	CallerScopes          *apikey.Set
	AuthorizeInTx         func(ctx context.Context, tx pgx.Tx) error
	EnforceActiveCap      bool
	RequireExplicitScopes bool
	ValidateFutureExpiry  bool
}

// RevokeOptions configures actor provenance and optional in-transaction
// authorization checks on API key revocation.
type RevokeOptions struct {
	Actor         AuditActor
	AuthorizeInTx func(ctx context.Context, tx pgx.Tx) error
}

// Database is the pool surface the operator service needs.
type Database interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Service owns the operator API-key use cases.
type Service struct {
	pool   Database
	random io.Reader
	newID  func() (string, error)
}

// NewService builds the operator API-key service.
func NewService(pool Database, random io.Reader) (*Service, error) {
	if pool == nil {
		return nil, errors.New("accesskeys: database pool is required")
	}
	if random == nil {
		return nil, errors.New("accesskeys: randomness source is required")
	}
	return &Service{pool: pool, random: random, newID: id.NewV7}, nil
}

// Create mints one API key and returns the raw token exactly once together with
// its operator-facing metadata. Preserves legacy CLI behavior (ActorService,
// omitted scopes default to events:write).
func (s *Service) Create(ctx context.Context, organizationID, name string, scopes []string, expiresAt *time.Time) (string, apikey.Metadata, error) {
	return s.CreateWithOptions(ctx, organizationID, name, scopes, expiresAt, CreateOptions{
		Actor: AuditActor{ActorType: audit.ActorService},
	})
}

// CreateWithOptions mints one API key enforcing caller policy options and
// recording actor-attributed audit metadata.
func (s *Service) CreateWithOptions(ctx context.Context, organizationID, name string, scopes []string, expiresAt *time.Time, opts CreateOptions) (string, apikey.Metadata, error) {
	granted, err := validateCreateInputs(organizationID, name, scopes, expiresAt, opts)
	if err != nil {
		return "", apikey.Metadata{}, err
	}
	token, prefix, err := apikey.Generate(s.random)
	if err != nil {
		return "", apikey.Metadata{}, err
	}
	verifier, err := apikey.Hash(token)
	if err != nil {
		return "", apikey.Metadata{}, err
	}
	keyID, err := s.newID()
	if err != nil {
		return "", apikey.Metadata{}, err
	}
	record := apikey.Record{
		ID:              keyID,
		OrganizationID:  organizationID,
		Name:            name,
		KeyPrefix:       prefix,
		SecretHash:      verifier,
		HashAlgorithm:   apikey.Algorithm(),
		Scopes:          granted,
		ExpiresAt:       expiresAt,
		CreatedByUserID: opts.CreatedByUserID,
	}
	actor := normalizeActor(opts.Actor)
	createdAt, txErr := s.persistCreatedKey(ctx, organizationID, record, actor, opts)
	if txErr != nil {
		return "", apikey.Metadata{}, txErr
	}
	record.CreatedAt = createdAt
	return token, record.Metadata(), nil
}

func validateCreateInputs(organizationID, name string, scopes []string, expiresAt *time.Time, opts CreateOptions) ([]string, error) {
	if _, err := secrets.ParseUUID(organizationID); err != nil {
		return nil, ErrOrganizationNotFound
	}
	if !validName(name) {
		return nil, ErrInvalidName
	}
	if opts.RequireExplicitScopes && len(scopes) == 0 {
		return nil, ErrMissingScopes
	}
	parsedScopes, err := apikey.ParseStrict(scopes)
	if err != nil {
		return nil, err
	}
	if opts.CallerScopes != nil && !parsedScopes.IsSubsetOf(*opts.CallerScopes) {
		return nil, ErrScopeEscalation
	}
	if opts.ValidateFutureExpiry && expiresAt != nil && !expiresAt.After(time.Now().UTC()) {
		return nil, ErrInvalidExpiry
	}
	return parsedScopes.CanonicalStrings(), nil
}

func (s *Service) persistCreatedKey(ctx context.Context, organizationID string, record apikey.Record, actor AuditActor, opts CreateOptions) (time.Time, error) {
	var createdAt time.Time
	txErr := s.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockActiveOrgForKeyWrite(ctx, tx, organizationID, opts.AuthorizeInTx, opts.ValidateFutureExpiry, record.ExpiresAt, opts.EnforceActiveCap); err != nil {
			return err
		}
		insertedAt, err := apikey.Insert(ctx, tx, record)
		if err != nil {
			if isNameConflict(err) {
				return ErrNameConflict
			}
			if isPrefixConflict(err) {
				return ErrPrefixCollision
			}
			return err
		}
		createdAt = insertedAt
		keyID := record.ID
		return s.writeAudit(ctx, tx, organizationID, actor, "apikey.created", &keyID, map[string]any{
			"name":   record.Name,
			"scopes": record.Scopes,
		})
	})
	return createdAt, txErr
}

func lockActiveOrgForKeyWrite(ctx context.Context, tx pgx.Tx, organizationID string, authorizeInTx func(context.Context, pgx.Tx) error, checkExpiry bool, expiresAt *time.Time, enforceCap bool) error {
	status, err := organization.Lock(ctx, tx, organizationID)
	if err != nil {
		if errors.Is(err, organization.ErrNotFound) {
			return ErrOrganizationNotFound
		}
		return err
	}
	if authorizeInTx != nil {
		if err := authorizeInTx(ctx, tx); err != nil {
			return err
		}
	}
	if status == organization.StatusArchived {
		return ErrOrganizationArchived
	}
	if status == organization.StatusSuspended {
		return ErrOrganizationSuspended
	}
	if checkExpiry && expiresAt != nil {
		var dbNow time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
			return fmt.Errorf("sample time for api key expiry: %w", err)
		}
		if !expiresAt.After(dbNow) {
			return ErrInvalidExpiry
		}
	}
	if enforceCap {
		activeCount, err := apikey.CountActive(ctx, tx, organizationID)
		if err != nil {
			return err
		}
		if activeCount >= MaxActivePerOrganization {
			return ErrActiveKeyCap
		}
	}
	return nil
}

// Get returns metadata for one API key belonging to organizationID.
func (s *Service) Get(ctx context.Context, organizationID, keyID string) (apikey.Metadata, error) {
	if _, err := secrets.ParseUUID(organizationID); err != nil {
		return apikey.Metadata{}, ErrOrganizationNotFound
	}
	if _, err := secrets.ParseUUID(keyID); err != nil {
		return apikey.Metadata{}, ErrKeyNotFound
	}
	record, err := apikey.GetMetadata(ctx, s.pool, organizationID, keyID)
	if errors.Is(err, apikey.ErrNotFound) {
		return apikey.Metadata{}, ErrKeyNotFound
	}
	if err != nil {
		return apikey.Metadata{}, err
	}
	return record, nil
}

// List returns the organization's keys newest first. Revoked keys stay visible.
func (s *Service) List(ctx context.Context, organizationID string) ([]apikey.Metadata, error) {
	if _, err := secrets.ParseUUID(organizationID); err != nil {
		return nil, ErrOrganizationNotFound
	}
	if _, err := organization.Read(ctx, s.pool, organizationID); err != nil {
		if errors.Is(err, organization.ErrNotFound) {
			return nil, ErrOrganizationNotFound
		}
		return nil, err
	}
	return apikey.List(ctx, s.pool, organizationID)
}

// ListPage returns one keyset-paginated slice of metadata newest-first.
func (s *Service) ListPage(ctx context.Context, organizationID, statusFilter string, afterTime *time.Time, afterID string, pageSize int) ([]apikey.Metadata, bool, error) {
	if _, err := secrets.ParseUUID(organizationID); err != nil {
		return nil, false, ErrOrganizationNotFound
	}
	if _, err := organization.Read(ctx, s.pool, organizationID); err != nil {
		if errors.Is(err, organization.ErrNotFound) {
			return nil, false, ErrOrganizationNotFound
		}
		return nil, false, err
	}
	return apikey.ListPage(ctx, s.pool, organizationID, statusFilter, afterTime, afterID, pageSize)
}

// Revoke marks one key revoked. Repeating it is a no-op; suspended
// organizations may revoke, archived organizations may not.
func (s *Service) Revoke(ctx context.Context, organizationID, keyID string) (apikey.Metadata, bool, error) {
	return s.RevokeWithActor(ctx, organizationID, keyID, AuditActor{ActorType: audit.ActorService})
}

// RevokeWithActor marks one key revoked and attributes the audit event to actor.
// API keys are barred from revoking themselves.
func (s *Service) RevokeWithActor(ctx context.Context, organizationID, keyID string, actor AuditActor) (apikey.Metadata, bool, error) {
	return s.RevokeWithOptions(ctx, organizationID, keyID, RevokeOptions{Actor: actor})
}

// RevokeWithOptions marks one key revoked enforcing optional in-transaction
// authorization under the organization lock and recording actor attribution.
func (s *Service) RevokeWithOptions(ctx context.Context, organizationID, keyID string, opts RevokeOptions) (apikey.Metadata, bool, error) {
	if _, err := secrets.ParseUUID(organizationID); err != nil {
		return apikey.Metadata{}, false, ErrOrganizationNotFound
	}
	if _, err := secrets.ParseUUID(keyID); err != nil {
		return apikey.Metadata{}, false, ErrKeyNotFound
	}
	actor := normalizeActor(opts.Actor)
	if actor.ActorType == audit.ActorAPIKey && actor.ActorID != nil && *actor.ActorID == keyID {
		return apikey.Metadata{}, false, ErrSelfRevocationForbidden
	}
	var record apikey.Metadata
	var changed bool
	txErr := s.inTx(ctx, func(tx pgx.Tx) error {
		status, err := organization.Lock(ctx, tx, organizationID)
		if err != nil {
			if errors.Is(err, organization.ErrNotFound) {
				return ErrOrganizationNotFound
			}
			return err
		}
		if opts.AuthorizeInTx != nil {
			if err := opts.AuthorizeInTx(ctx, tx); err != nil {
				return err
			}
		}
		if status == organization.StatusArchived {
			return ErrOrganizationArchived
		}
		var revokedByUserID *string
		if actor.ActorType == audit.ActorUser && actor.ActorID != nil && *actor.ActorID != "" {
			uid := *actor.ActorID
			revokedByUserID = &uid
		}
		record, changed, err = apikey.RevokeByUser(ctx, tx, organizationID, keyID, revokedByUserID)
		if errors.Is(err, apikey.ErrNotFound) {
			return ErrKeyNotFound
		}
		if err != nil {
			return err
		}
		if !changed {
			return nil
		}
		return s.writeAudit(ctx, tx, organizationID, actor, "apikey.revoked", &keyID, nil)
	})
	if txErr != nil {
		return apikey.Metadata{}, false, txErr
	}
	return record, changed, nil
}

func (s *Service) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin api key transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit api key transaction: %w", err)
	}
	return nil
}

func normalizeActor(actor AuditActor) AuditActor {
	if actor.ActorType == "" {
		actor.ActorType = audit.ActorService
	}
	return actor
}

func (s *Service) writeAudit(ctx context.Context, tx pgx.Tx, organizationID string, actor AuditActor, action string, targetID *string, metadata map[string]any) error {
	auditID, err := s.newID()
	if err != nil {
		return err
	}
	return audit.Insert(ctx, tx, audit.Record{
		ID:             auditID,
		OrganizationID: organizationID,
		ActorType:      actor.ActorType,
		ActorID:        actor.ActorID,
		Action:         action,
		TargetType:     audit.TargetAPIKey,
		TargetID:       targetID,
		IP:             actor.IP,
		UserAgent:      actor.UserAgent,
		Metadata:       metadata,
	})
}

func isNameConflict(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_api_keys_org_name"
}

func isPrefixConflict(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_api_keys_prefix"
}

func validName(name string) bool {
	if !utf8.ValidString(name) {
		return false
	}
	count := utf8.RuneCountInString(name)
	if count < 1 || count > MaxNameLength {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
