// Package retention implements the OD-P14-06 bounded, leaf-first data retention
// purger preserving FK ON DELETE RESTRICT, delivery secret snapshots, and live
// delivery dependencies.
package retention

import (
	"errors"
	"time"
)

// Approved OD-P14-06 retention windows and owner-approved 30-day soft-deleted
// endpoint secret-scrub grace period.
const (
	DefaultEventsRetention          = 90 * 24 * time.Hour
	DefaultDeliveriesRetention      = 90 * 24 * time.Hour
	DefaultOutboxRetention          = 7 * 24 * time.Hour
	DefaultRetryRequestsRetention   = 72 * time.Hour
	DefaultSessionsRetention        = 30 * 24 * time.Hour
	DefaultInvitationsRetention     = 30 * 24 * time.Hour
	MinAuditLogsRetention           = 365 * 24 * time.Hour
	DefaultEndpointSecretScrubGrace = 30 * 24 * time.Hour

	DefaultBatchSize         = 500
	DefaultMaxBatchesPerTick = 5
	DefaultInterval          = 15 * time.Minute
)

// Policy defines retention horizons and batch bounds.
//
// EndpointSecretScrubGrace defaults to the owner-approved 30-day grace period
// (720h). Setting it to 0 explicitly disables soft-deleted endpoint secret
// scrubbing; negative values are rejected fail-closed.
type Policy struct {
	EventsRetention          time.Duration
	DeliveriesRetention      time.Duration
	OutboxRetention          time.Duration
	RetryRequestsRetention   time.Duration
	SessionsRetention        time.Duration
	InvitationsRetention     time.Duration
	AuditLogsMinRetention    time.Duration
	EndpointSecretScrubGrace time.Duration // 0 disables soft-deleted endpoint secret scrubbing
	BatchSize                int
	MaxBatchesPerTick        int
	Interval                 time.Duration
}

// DefaultPolicy returns the approved OD-P14-06 defaults including the
// owner-approved 30-day soft-deleted endpoint secret-scrub grace period.
func DefaultPolicy() Policy {
	return Policy{
		EventsRetention:          DefaultEventsRetention,
		DeliveriesRetention:      DefaultDeliveriesRetention,
		OutboxRetention:          DefaultOutboxRetention,
		RetryRequestsRetention:   DefaultRetryRequestsRetention,
		SessionsRetention:        DefaultSessionsRetention,
		InvitationsRetention:     DefaultInvitationsRetention,
		AuditLogsMinRetention:    MinAuditLogsRetention,
		EndpointSecretScrubGrace: DefaultEndpointSecretScrubGrace,
		BatchSize:                DefaultBatchSize,
		MaxBatchesPerTick:        DefaultMaxBatchesPerTick,
		Interval:                 DefaultInterval,
	}
}

// Validate checks retention horizons and batching invariants fail-closed.
func (p Policy) Validate() error {
	if p.EventsRetention <= 0 {
		return errors.New("retention: events retention must be positive")
	}
	if p.DeliveriesRetention <= 0 {
		return errors.New("retention: deliveries retention must be positive")
	}
	if p.OutboxRetention <= 0 {
		return errors.New("retention: outbox retention must be positive")
	}
	if p.RetryRequestsRetention <= 0 {
		return errors.New("retention: retry requests retention must be positive")
	}
	if p.SessionsRetention <= 0 {
		return errors.New("retention: sessions retention must be positive")
	}
	if p.InvitationsRetention <= 0 {
		return errors.New("retention: invitations retention must be positive")
	}
	if p.AuditLogsMinRetention < MinAuditLogsRetention {
		return errors.New("retention: audit logs retention must be at least 365 days")
	}
	if p.EndpointSecretScrubGrace < 0 {
		return errors.New("retention: endpoint secret scrub grace period must not be negative")
	}
	if p.BatchSize <= 0 {
		return errors.New("retention: batch size must be positive")
	}
	if p.MaxBatchesPerTick <= 0 {
		return errors.New("retention: max batches per tick must be positive")
	}
	if p.Interval <= 0 {
		return errors.New("retention: interval must be positive")
	}
	return nil
}
