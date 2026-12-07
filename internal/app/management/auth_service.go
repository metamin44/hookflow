package management

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/session"
	"github.com/metamin44/hookflow/internal/modules/user"
	"github.com/metamin44/hookflow/internal/platform/phc"
)

// LoginResult is the authenticated login response and session cookie metadata.
type LoginResult struct {
	User                 user.Profile                  `json:"user"`
	SessionID            string                        `json:"session_id"`
	ActiveOrganizationID *string                       `json:"active_organization_id,omitempty"`
	Organizations        []membership.UserOrganization `json:"organizations"`
	RawToken             string                        `json:"-"`
	CookieExpiry         time.Time                     `json:"-"`
}

// SwitchOrgResult is returned when switching the session's active organization.
type SwitchOrgResult struct {
	SessionID            string    `json:"session_id"`
	ActiveOrganizationID string    `json:"active_organization_id"`
	Role                 string    `json:"role"`
	RawToken             string    `json:"-"`
	CookieExpiry         time.Time `json:"-"`
}

// Login authenticates an email/password pair using bounded Argon2id verification
// and dummy verification for unknown/disabled/passwordless accounts, rotating
// a fresh PostgreSQL session and enforcing MaxActive concurrent sessions.
func (sa *SessionAuthenticator) Login(ctx context.Context, email, password string, meta RequestMeta) (LoginResult, error) {
	if sa == nil {
		return LoginResult{}, unauthorizedSession("session_auth_unavailable", "human session authentication is not configured")
	}
	normEmail, err := user.ValidateEmail(email)
	if err != nil {
		return LoginResult{}, fieldRejection("email", "invalid_email", "email must be a valid email address")
	}
	if len(password) == 0 || len(password) > user.MaxPasswordLength {
		return LoginResult{}, fieldRejection("password", "invalid_password", "password length is invalid")
	}
	if sa.loginLimiter != nil {
		var ip string
		if meta.IP != nil {
			ip = *meta.IP
		}
		if allowed, retryAfter := sa.loginLimiter.Allow(ip, normEmail); !allowed {
			sa.recordSecurityEventBestEffort(ctx, nil, "auth.login", user.OutcomeBlocked, meta, map[string]any{"reason": "rate_limited"})
			return LoginResult{}, tooManyRequests(retryAfter)
		}
	}

	u, err := user.FindByEmail(ctx, sa.db, normEmail)
	var verifyErr error
	switch {
	case errors.Is(err, user.ErrNotFound):
		_ = sa.verifier.DummyVerify(ctx, probePassword(password))
		verifyErr = phc.ErrMismatch
	case err != nil:
		return LoginResult{}, internalError()
	case u.Status != user.StatusActive || u.PasswordHash == nil:
		_ = sa.verifier.DummyVerify(ctx, probePassword(password))
		verifyErr = phc.ErrMismatch
	default:
		verifyErr = sa.verifier.Verify(ctx, password, *u.PasswordHash)
	}
	if verifyErr != nil {
		var uid *string
		if err == nil && u.ID != "" {
			idCopy := u.ID
			uid = &idCopy
		}
		sa.recordSecurityEventBestEffort(ctx, uid, "auth.login", user.OutcomeFailure, meta, map[string]any{"reason": "invalid_credentials"})
		return LoginResult{}, unauthorizedSession("invalid_credentials", "invalid email or password")
	}

	verifiedHash := *u.PasswordHash

	var (
		orgs          []membership.UserOrganization
		inserted      session.Record
		rawToken      string
		activeOrgID   *string
		lockedProfile user.Profile
	)
	secEventID, err := sa.newID()
	if err != nil {
		return LoginResult{}, internalError()
	}

	txErr := sa.inTx(ctx, func(tx pgx.Tx) error {
		locked, err := user.FindByIDForUpdate(ctx, tx, u.ID)
		if errors.Is(err, user.ErrNotFound) ||
			(err == nil && (locked.Status != user.StatusActive || locked.PasswordHash == nil || *locked.PasswordHash != verifiedHash)) {
			return unauthorizedSession("invalid_credentials", "invalid email or password")
		}
		if err != nil {
			return err
		}
		lockedProfile = locked.Profile()
		orgs, err = membership.ListByUser(ctx, tx, locked.ID)
		if err != nil {
			return err
		}
		if len(orgs) == 1 {
			orgCopy := orgs[0].OrganizationID
			activeOrgID = &orgCopy
		}
		inserted, rawToken, err = sa.insertRotatedSession(ctx, tx, locked.ID, activeOrgID, meta, nil)
		if err != nil {
			return err
		}
		if err := session.RevokeExcessOldest(ctx, tx, locked.ID, sa.cfg.MaxActive, inserted.CreatedAt); err != nil {
			return err
		}
		if err := user.TouchLastLogin(ctx, tx, locked.ID); err != nil {
			return err
		}
		uid := locked.ID
		return user.InsertSecurityEvent(ctx, tx, user.SecurityEvent{
			ID:        secEventID,
			UserID:    &uid,
			EventType: "auth.login",
			Outcome:   user.OutcomeSuccess,
			IP:        meta.IP,
			UserAgent: meta.UserAgent,
			Metadata:  map[string]any{"session_id": inserted.ID},
		})
	})
	if txErr != nil {
		var httpErr *HTTPError
		if errors.As(txErr, &httpErr) {
			return LoginResult{}, httpErr
		}
		return LoginResult{}, internalError()
	}
	return LoginResult{
		User:                 lockedProfile,
		SessionID:            inserted.ID,
		ActiveOrganizationID: inserted.ActiveOrganizationID,
		Organizations:        orgs,
		RawToken:             rawToken,
		CookieExpiry:         inserted.AbsoluteExpiresAt,
	}, nil
}

// Logout revokes the current human session and logs the event.
func (sa *SessionAuthenticator) Logout(ctx context.Context, identity Identity, meta RequestMeta) error {
	secID, err := sa.newID()
	if err != nil {
		return internalError()
	}
	return sa.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := session.RevokeByID(ctx, tx, identity.UserID, identity.SessionID); err != nil && !errors.Is(err, session.ErrNotFound) {
			return err
		}
		uid := identity.UserID
		return user.InsertSecurityEvent(ctx, tx, user.SecurityEvent{
			ID:        secID,
			UserID:    &uid,
			EventType: "auth.logout",
			Outcome:   user.OutcomeSuccess,
			IP:        meta.IP,
			UserAgent: meta.UserAgent,
			Metadata:  map[string]any{"session_id": identity.SessionID},
		})
	})
}

// LogoutAll revokes every active session belonging to identity.UserID.
func (sa *SessionAuthenticator) LogoutAll(ctx context.Context, identity Identity, meta RequestMeta) error {
	secID, err := sa.newID()
	if err != nil {
		return internalError()
	}
	return sa.inTx(ctx, func(tx pgx.Tx) error {
		if err := session.RevokeAllByUser(ctx, tx, identity.UserID); err != nil {
			return err
		}
		uid := identity.UserID
		return user.InsertSecurityEvent(ctx, tx, user.SecurityEvent{
			ID:        secID,
			UserID:    &uid,
			EventType: "auth.logout_all",
			Outcome:   user.OutcomeSuccess,
			IP:        meta.IP,
			UserAgent: meta.UserAgent,
		})
	})
}

// SwitchActiveOrganization verifies live membership in targetOrgID, strictly
// revokes the caller's live session, rotates the session token/ID against
// PostgreSQL transaction time, and records both org-scoped and security events.
//
// Canonical lock order inside transaction: users (FOR NO KEY UPDATE) -> user_sessions.
func (sa *SessionAuthenticator) SwitchActiveOrganization(ctx context.Context, auth AuthenticatedHuman, targetOrgID string, meta RequestMeta) (SwitchOrgResult, error) {
	if !canonicalUUID(targetOrgID) {
		return SwitchOrgResult{}, fieldRejection("organization_id", "invalid_organization_id", "organization_id must be a canonical UUID")
	}
	secID, err := sa.newID()
	if err != nil {
		return SwitchOrgResult{}, internalError()
	}
	auditID, err := sa.newID()
	if err != nil {
		return SwitchOrgResult{}, internalError()
	}

	var switched SwitchOrgResult
	txErr := sa.inTx(ctx, func(tx pgx.Tx) error {
		locked, err := user.FindByIDForUpdate(ctx, tx, auth.Identity.UserID)
		if errors.Is(err, user.ErrNotFound) || (err == nil && locked.Status != user.StatusActive) {
			return unauthorizedSession("invalid_session", "session credential is invalid or expired")
		}
		if err != nil {
			return err
		}
		m, err := membership.FindAuthMembership(ctx, tx, targetOrgID, locked.ID)
		if errors.Is(err, membership.ErrNotFound) {
			return notFound()
		}
		if err != nil {
			return err
		}
		if _, err := session.RevokeLiveByID(ctx, tx, locked.ID, auth.Identity.SessionID); err != nil {
			if errors.Is(err, session.ErrNotFound) {
				return unauthorizedSession("invalid_session", "session credential is invalid or expired")
			}
			return err
		}
		orgCopy := m.OrganizationID
		inserted, rawToken, err := sa.insertRotatedSession(ctx, tx, locked.ID, &orgCopy, meta, &auth.Session.AbsoluteExpiresAt)
		if err != nil {
			return err
		}
		uid := locked.ID
		if err := audit.Insert(ctx, tx, audit.Record{
			ID:             auditID,
			OrganizationID: m.OrganizationID,
			ActorType:      audit.ActorUser,
			ActorID:        &uid,
			Action:         "auth.org_switched",
			TargetType:     audit.TargetSession,
			TargetID:       &inserted.ID,
			IP:             meta.IP,
			UserAgent:      meta.UserAgent,
			Metadata:       map[string]any{"role": m.Role},
		}); err != nil {
			return err
		}
		if err := user.InsertSecurityEvent(ctx, tx, user.SecurityEvent{
			ID:        secID,
			UserID:    &uid,
			EventType: "auth.org_switched",
			Outcome:   user.OutcomeSuccess,
			IP:        meta.IP,
			UserAgent: meta.UserAgent,
			Metadata:  map[string]any{"organization_id": m.OrganizationID},
		}); err != nil {
			return err
		}
		switched = SwitchOrgResult{
			SessionID:            inserted.ID,
			ActiveOrganizationID: m.OrganizationID,
			Role:                 m.Role,
			RawToken:             rawToken,
			CookieExpiry:         inserted.AbsoluteExpiresAt,
		}
		return nil
	})
	if txErr != nil {
		return SwitchOrgResult{}, txErr
	}
	return switched, nil
}

// RevokeOwnedSession revokes targetSessionID if it belongs to identity.UserID.
func (sa *SessionAuthenticator) RevokeOwnedSession(ctx context.Context, identity Identity, targetSessionID string, meta RequestMeta) error {
	if !canonicalUUID(targetSessionID) {
		return notFound()
	}
	secID, err := sa.newID()
	if err != nil {
		return internalError()
	}
	return sa.inTx(ctx, func(tx pgx.Tx) error {
		_, err := session.RevokeByID(ctx, tx, identity.UserID, targetSessionID)
		if errors.Is(err, session.ErrNotFound) {
			return notFound()
		}
		if err != nil {
			return err
		}
		uid := identity.UserID
		return user.InsertSecurityEvent(ctx, tx, user.SecurityEvent{
			ID:        secID,
			UserID:    &uid,
			EventType: "auth.session_revoked",
			Outcome:   user.OutcomeSuccess,
			IP:        meta.IP,
			UserAgent: meta.UserAgent,
			Metadata:  map[string]any{"revoked_session_id": targetSessionID},
		})
	})
}

// ChangePassword verifies currentPassword outside the transaction, then inside
// the transaction locks the user, confirms the password hash and caller session
// are unchanged/live, updates the PHC verifier, revokes all prior sessions, and
// rotates a fresh replacement session aligned to PostgreSQL transaction time.
//
// Canonical lock order inside transaction: users (FOR NO KEY UPDATE) -> user_sessions.
func (sa *SessionAuthenticator) ChangePassword(ctx context.Context, auth AuthenticatedHuman, currentPassword, newPassword string, meta RequestMeta) (string, time.Time, error) {
	if len(currentPassword) == 0 || len(currentPassword) > user.MaxPasswordLength {
		return "", time.Time{}, fieldRejection("current_password", "invalid_password", "current_password length is invalid")
	}
	if err := user.ValidatePassword(newPassword); err != nil {
		return "", time.Time{}, fieldRejection("new_password", "invalid_password", err.Error())
	}

	u, err := user.FindByID(ctx, sa.db, auth.Identity.UserID)
	if err != nil || u.Status != user.StatusActive || u.PasswordHash == nil {
		return "", time.Time{}, unauthorizedSession("invalid_credentials", "current password could not be verified")
	}
	verifiedHash := *u.PasswordHash
	if err := sa.verifier.Verify(ctx, currentPassword, verifiedHash); err != nil {
		uid := u.ID
		sa.recordSecurityEventBestEffort(ctx, &uid, "password.change", user.OutcomeFailure, meta, map[string]any{"reason": "invalid_current_password"})
		return "", time.Time{}, unauthorizedSession("invalid_credentials", "current password is incorrect")
	}

	newHash, err := phc.HashWithReader(newPassword, sa.random)
	if err != nil {
		return "", time.Time{}, internalError()
	}
	secID, err := sa.newID()
	if err != nil {
		return "", time.Time{}, internalError()
	}

	var rawToken string
	var rotated session.Record
	txErr := sa.inTx(ctx, func(tx pgx.Tx) error {
		locked, err := user.FindByIDForUpdate(ctx, tx, auth.Identity.UserID)
		if errors.Is(err, user.ErrNotFound) || (err == nil && locked.Status != user.StatusActive) {
			return unauthorizedSession("invalid_session", "account is no longer active")
		}
		if err != nil {
			return err
		}
		if locked.PasswordHash == nil || *locked.PasswordHash != verifiedHash {
			return unauthorizedSession("invalid_credentials", "current password is no longer valid")
		}
		if _, err := session.RevokeLiveByID(ctx, tx, locked.ID, auth.Identity.SessionID); err != nil {
			if errors.Is(err, session.ErrNotFound) {
				return unauthorizedSession("invalid_session", "session credential is invalid or expired")
			}
			return err
		}
		if _, err := user.UpdatePassword(ctx, tx, locked.ID, newHash, nil); err != nil {
			return err
		}
		if err := session.RevokeAllByUser(ctx, tx, locked.ID); err != nil {
			return err
		}
		rotated, rawToken, err = sa.insertRotatedSession(ctx, tx, locked.ID, auth.Session.ActiveOrganizationID, meta, nil)
		if err != nil {
			return err
		}
		uid := locked.ID
		return user.InsertSecurityEvent(ctx, tx, user.SecurityEvent{
			ID:        secID,
			UserID:    &uid,
			EventType: "password.changed",
			Outcome:   user.OutcomeSuccess,
			IP:        meta.IP,
			UserAgent: meta.UserAgent,
			Metadata:  map[string]any{"session_id": rotated.ID},
		})
	})
	if txErr != nil {
		return "", time.Time{}, txErr
	}
	return rawToken, rotated.AbsoluteExpiresAt, nil
}

func (sa *SessionAuthenticator) insertRotatedSession(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	activeOrgID *string,
	meta RequestMeta,
	fixedAbsExp *time.Time,
) (session.Record, string, error) {
	dbNow, err := session.DBNow(ctx, tx)
	if err != nil {
		return session.Record{}, "", err
	}
	var absExp, idleExp time.Time
	if fixedAbsExp != nil {
		absExp = fixedAbsExp.UTC()
		if !absExp.After(dbNow) {
			return session.Record{}, "", unauthorizedSession("invalid_session", "session credential is invalid or expired")
		}
		idleExp = dbNow.Add(sa.cfg.IdleTTL)
		if idleExp.After(absExp) {
			idleExp = absExp
		}
		if !idleExp.After(dbNow) {
			return session.Record{}, "", unauthorizedSession("invalid_session", "session credential is invalid or expired")
		}
	} else {
		idleExp = dbNow.Add(sa.cfg.IdleTTL)
		absExp = dbNow.Add(sa.cfg.AbsoluteTTL)
	}
	rawToken, tokenHash, err := session.Generate(sa.random)
	if err != nil {
		return session.Record{}, "", internalError()
	}
	sessID, err := sa.newID()
	if err != nil {
		return session.Record{}, "", internalError()
	}
	inserted, err := session.Insert(ctx, tx, session.Record{
		ID:                   sessID,
		UserID:               userID,
		ActiveOrganizationID: activeOrgID,
		TokenHash:            tokenHash,
		IP:                   meta.IP,
		UserAgent:            meta.UserAgent,
		IdleExpiresAt:        idleExp,
		AbsoluteExpiresAt:    absExp,
	})
	if err != nil {
		return session.Record{}, "", err
	}
	return inserted, rawToken, nil
}

func (sa *SessionAuthenticator) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := sa.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin session transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit session transaction: %w", err)
	}
	return nil
}

func (sa *SessionAuthenticator) recordSecurityEventBestEffort(ctx context.Context, userID *string, eventType, outcome string, meta RequestMeta, metadata map[string]any) {
	if sa == nil || sa.db == nil || sa.newID == nil {
		return
	}
	eid, err := sa.newID()
	if err != nil {
		return
	}
	evCtx, cancel := context.WithTimeout(ctx, lastUsedTouchTimeout)
	defer cancel()
	_ = user.InsertSecurityEvent(evCtx, sa.db, user.SecurityEvent{
		ID:        eid,
		UserID:    userID,
		EventType: eventType,
		Outcome:   outcome,
		IP:        meta.IP,
		UserAgent: meta.UserAgent,
		Metadata:  metadata,
	})
}

func probePassword(password string) string {
	if len(password) > phc.MaxPHCLength {
		return password[:phc.MaxPHCLength]
	}
	return password
}
