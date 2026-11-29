// Package kekops implements provider-neutral KEK reference auditing and
// concurrency-fenced envelope rewrapping for HookFlow.
//
// It never decrypts webhook secret plaintext and never logs or prints key
// material, wrapped DEK bytes, or raw envelope strings.
package kekops

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/metamin44/hookflow/internal/platform/kek"
	"github.com/metamin44/hookflow/internal/platform/secrets"
)

const defaultBatchSize = 500

// Querier is the minimal pgx read surface needed by Audit.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// AuditOptions configures a read-only database KEK reference audit.
type AuditOptions struct {
	BatchSize        int
	AllowedKIDs      []string
	AllowedProviders []string
	CheckRetireKID   string
}

// ReferenceKey identifies one (table, provider, kid) tuple found in storage.
type ReferenceKey struct {
	Table    string
	Provider string
	KID      string
}

// Finding records a malformed or unallowlisted envelope using row identifiers
// and a static reason only — never raw envelope bytes or secret material.
type Finding struct {
	Table  string
	RowID  string
	Reason string
}

// AuditReport summarizes actual database KEK references across endpoints
// (including soft-deleted rows) and deliveries (live and terminal snapshots).
type AuditReport struct {
	EndpointsScanned     int
	EndpointsEmpty       int
	DeliveriesScanned    int
	DeliveriesLive       int
	DeliveriesTerminal   int
	DeliveriesEmpty      int
	Counts               map[ReferenceKey]int
	MalformedFindings    []Finding
	UnallowlistedFinding []Finding
}

// ReferencesForKID returns the total number of valid envelope references to kid
// across endpoints and deliveries.
func (r AuditReport) ReferencesForKID(kid string) int {
	total := 0
	for key, count := range r.Counts {
		if key.KID == kid {
			total += count
		}
	}
	return total
}

// CanRetire reports whether kid has zero references across all endpoints
// (including soft-deleted rows) and all retained deliveries, AND zero malformed
// envelopes exist (since an unparseable envelope could still depend on kid).
func (r AuditReport) CanRetire(kid string) bool {
	if kid == "" {
		return false
	}
	return len(r.MalformedFindings) == 0 && r.ReferencesForKID(kid) == 0
}

// SortedKeys returns deterministic sorted reference keys for stable reporting.
func (r AuditReport) SortedKeys() []ReferenceKey {
	keys := make([]ReferenceKey, 0, len(r.Counts))
	for k := range r.Counts {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b ReferenceKey) int {
		if a.Table != b.Table {
			if a.Table < b.Table {
				return -1
			}
			return 1
		}
		if a.Provider != b.Provider {
			if a.Provider < b.Provider {
				return -1
			}
			return 1
		}
		if a.KID < b.KID {
			return -1
		}
		if a.KID > b.KID {
			return 1
		}
		return 0
	})
	return keys
}

// Audit scans all endpoints (including soft-deleted rows) and all deliveries in
// bounded keyset pages, decoding envelope headers strictly without decrypting.
func Audit(ctx context.Context, db Querier, opts AuditOptions) (AuditReport, error) {
	if db == nil {
		return AuditReport{}, errors.New("kek audit: database querier is required")
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}

	report := AuditReport{
		Counts: make(map[ReferenceKey]int),
	}

	if err := auditEndpoints(ctx, db, batchSize, opts, &report); err != nil {
		return AuditReport{}, err
	}
	if err := auditDeliveries(ctx, db, batchSize, opts, &report); err != nil {
		return AuditReport{}, err
	}
	return report, nil
}

const auditEndpointsSQL = `
SELECT id::text, secret_encrypted
  FROM endpoints
 WHERE ($1::uuid IS NULL OR id > $1::uuid)
 ORDER BY id
 LIMIT $2`

const auditDeliveriesSQL = `
SELECT id::text, state, secret_encrypted
  FROM deliveries
 WHERE ($1::uuid IS NULL OR id > $1::uuid)
 ORDER BY id
 LIMIT $2`

func auditEndpoints(ctx context.Context, db Querier, batchSize int, opts AuditOptions, report *AuditReport) error {
	var cursor *string
	for {
		rows, err := db.Query(ctx, auditEndpointsSQL, cursor, batchSize)
		if err != nil {
			return fmt.Errorf("kek audit endpoints query: %w", err)
		}
		count := 0
		var lastID string
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return fmt.Errorf("kek audit endpoints scan: %w", err)
			}
			count++
			lastID = id
			report.EndpointsScanned++
			if raw == "" {
				report.EndpointsEmpty++
				continue
			}
			classifyEnvelope("endpoints", id, raw, opts, report)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("kek audit endpoints rows: %w", err)
		}
		rows.Close()
		if count < batchSize {
			return nil
		}
		next := lastID
		cursor = &next
	}
}

func auditDeliveries(ctx context.Context, db Querier, batchSize int, opts AuditOptions, report *AuditReport) error {
	var cursor *string
	for {
		rows, err := db.Query(ctx, auditDeliveriesSQL, cursor, batchSize)
		if err != nil {
			return fmt.Errorf("kek audit deliveries query: %w", err)
		}
		count := 0
		var lastID string
		for rows.Next() {
			var id, state, raw string
			if err := rows.Scan(&id, &state, &raw); err != nil {
				rows.Close()
				return fmt.Errorf("kek audit deliveries scan: %w", err)
			}
			count++
			lastID = id
			report.DeliveriesScanned++
			if state == "pending" || state == "retrying" {
				report.DeliveriesLive++
			} else {
				report.DeliveriesTerminal++
			}
			if raw == "" {
				report.DeliveriesEmpty++
				continue
			}
			classifyEnvelope("deliveries", id, raw, opts, report)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("kek audit deliveries rows: %w", err)
		}
		rows.Close()
		if count < batchSize {
			return nil
		}
		next := lastID
		cursor = &next
	}
}

func classifyEnvelope(table, rowID, raw string, opts AuditOptions, report *AuditReport) {
	env, err := secrets.Decode(raw)
	if err != nil {
		report.MalformedFindings = append(report.MalformedFindings, Finding{
			Table:  table,
			RowID:  rowID,
			Reason: staticEnvelopeReason(err),
		})
		return
	}
	providerName := kek.NameForProvider(env.Provider)
	if providerName == "" {
		report.MalformedFindings = append(report.MalformedFindings, Finding{
			Table:  table,
			RowID:  rowID,
			Reason: "unsupported_provider",
		})
		return
	}
	report.Counts[ReferenceKey{
		Table:    table,
		Provider: providerName,
		KID:      env.KID,
	}]++

	if len(opts.AllowedProviders) > 0 && !slices.Contains(opts.AllowedProviders, providerName) {
		report.UnallowlistedFinding = append(report.UnallowlistedFinding, Finding{
			Table:  table,
			RowID:  rowID,
			Reason: "provider_not_allowlisted",
		})
	}
	if len(opts.AllowedKIDs) > 0 && !slices.Contains(opts.AllowedKIDs, env.KID) {
		report.UnallowlistedFinding = append(report.UnallowlistedFinding, Finding{
			Table:  table,
			RowID:  rowID,
			Reason: "kid_not_allowlisted",
		})
	}
}

func staticEnvelopeReason(err error) string {
	switch {
	case errors.Is(err, secrets.ErrUnsupported):
		return "unsupported_envelope"
	default:
		return "malformed_envelope"
	}
}
