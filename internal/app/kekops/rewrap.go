package kekops

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metamin44/hookflow/internal/platform/kek"
	"github.com/metamin44/hookflow/internal/platform/secrets"
)

// ExecQuerier is the pgx pool surface needed by RewrapEndpoints.
type ExecQuerier interface {
	Querier
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// RewrapOptions configures concurrency-fenced endpoint envelope rewrapping.
// Deliveries retain immutable secret snapshots for their retention window and
// are never mutated by RewrapEndpoints.
type RewrapOptions struct {
	TargetProvider byte
	BatchSize      int
	MaxRows        int
	DryRun         bool
}

// RewrapReport records counts of endpoint rewrap outcomes without ever carrying
// envelope bytes, plaintext secrets, or key material.
type RewrapReport struct {
	Scanned           int
	AlreadyCurrent    int
	SkippedEmpty      int
	Rewrapped         int
	DryRunCandidates  int
	SkippedConcurrent int
	Failed            int
	Failures          []Finding
}

const listEndpointsForRewrapSQL = `
SELECT id::text, organization_id::text, secret_encrypted
  FROM endpoints
 WHERE ($1::uuid IS NULL OR id > $1::uuid)
 ORDER BY id
 LIMIT $2`

// casUpdateEndpointSecretSQL fences rewrap against concurrent secret rotation
// or deletion-scrub: if secret_encrypted changed while KEK I/O was in flight,
// 0 rows are updated and the newer secret is preserved untouched.
const casUpdateEndpointSecretSQL = `
UPDATE endpoints
   SET secret_encrypted = $4,
       updated_at = now()
 WHERE organization_id = $1::uuid
   AND id = $2::uuid
   AND secret_encrypted = $3`

// RewrapEndpoints rewraps non-empty endpoint envelopes (including soft-deleted
// endpoints so old KEKs can retire cleanly) under provider.CurrentKID() using
// optimistic compare-and-swap fencing so no DB lock is held during KEK I/O and
// concurrent secret rotations are never overwritten.
func RewrapEndpoints(ctx context.Context, db ExecQuerier, provider kek.Provider, opts RewrapOptions) (RewrapReport, error) {
	if db == nil {
		return RewrapReport{}, errors.New("kek rewrap: database handle is required")
	}
	if provider == nil {
		return RewrapReport{}, errors.New("kek rewrap: provider is required")
	}
	if !secrets.ValidProvider(opts.TargetProvider) {
		return RewrapReport{}, errors.New("kek rewrap: target provider tag is invalid")
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}

	var report RewrapReport
	var cursor *string
	for {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		limit := batchSize
		if opts.MaxRows > 0 && report.Scanned+limit > opts.MaxRows {
			limit = opts.MaxRows - report.Scanned
			if limit <= 0 {
				return report, nil
			}
		}

		rows, err := db.Query(ctx, listEndpointsForRewrapSQL, cursor, limit)
		if err != nil {
			return report, fmt.Errorf("kek rewrap list endpoints: %w", err)
		}
		type candidate struct {
			id     string
			orgID  string
			secret string
		}
		batch := make([]candidate, 0, limit)
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.id, &c.orgID, &c.secret); err != nil {
				rows.Close()
				return report, fmt.Errorf("kek rewrap scan endpoint: %w", err)
			}
			batch = append(batch, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return report, fmt.Errorf("kek rewrap rows: %w", err)
		}
		rows.Close()

		if len(batch) == 0 {
			return report, nil
		}

		for _, item := range batch {
			report.Scanned++
			if item.secret == "" {
				report.SkippedEmpty++
				continue
			}
			env, err := secrets.Decode(item.secret)
			if err != nil {
				report.Failed++
				report.Failures = append(report.Failures, Finding{
					Table:  "endpoints",
					RowID:  item.id,
					Reason: staticEnvelopeReason(err),
				})
				continue
			}
			if env.KID == provider.CurrentKID() && env.Provider == opts.TargetProvider {
				report.AlreadyCurrent++
				continue
			}
			if opts.DryRun {
				report.DryRunCandidates++
				continue
			}

			orgUUID, err := secrets.ParseUUID(item.orgID)
			if err != nil {
				report.Failed++
				report.Failures = append(report.Failures, Finding{Table: "endpoints", RowID: item.id, Reason: "invalid_organization_id"})
				continue
			}
			epUUID, err := secrets.ParseUUID(item.id)
			if err != nil {
				report.Failed++
				report.Failures = append(report.Failures, Finding{Table: "endpoints", RowID: item.id, Reason: "invalid_endpoint_id"})
				continue
			}

			rewrapped, changed, err := kek.RewrapEnvelope(ctx, provider, opts.TargetProvider, item.secret, [16]byte(orgUUID), [16]byte(epUUID))
			if err != nil {
				if ctx.Err() != nil {
					return report, ctx.Err()
				}
				report.Failed++
				report.Failures = append(report.Failures, Finding{
					Table:  "endpoints",
					RowID:  item.id,
					Reason: staticRewrapReason(err),
				})
				continue
			}
			if !changed {
				report.AlreadyCurrent++
				continue
			}

			tag, err := db.Exec(ctx, casUpdateEndpointSecretSQL, item.orgID, item.id, item.secret, rewrapped)
			if err != nil {
				return report, fmt.Errorf("kek rewrap update endpoint: %w", err)
			}
			if tag.RowsAffected() == 0 {
				report.SkippedConcurrent++
				continue
			}
			report.Rewrapped++
		}

		if len(batch) < limit || (opts.MaxRows > 0 && report.Scanned >= opts.MaxRows) {
			return report, nil
		}
		lastID := batch[len(batch)-1].id
		cursor = &lastID
	}
}

func staticRewrapReason(err error) string {
	switch {
	case errors.Is(err, kek.ErrTransient):
		return "provider_transient"
	case errors.Is(err, kek.ErrUnknownKID):
		return "unknown_kid"
	case errors.Is(err, kek.ErrUnsupportedProvider):
		return "unsupported_provider"
	case errors.Is(err, kek.ErrAuthentication):
		return "authentication_failed"
	case errors.Is(err, kek.ErrInvalidWrappedKey):
		return "invalid_wrapped_key"
	case errors.Is(err, kek.ErrPermanent):
		return "provider_permanent"
	default:
		return "rewrap_failed"
	}
}
