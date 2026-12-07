package management

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/history"
	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/organization"
	"github.com/metamin44/hookflow/internal/modules/session"
	"github.com/metamin44/hookflow/internal/modules/user"
)

// MembersListResult holds one keyset-paginated page of organization members.
type MembersListResult struct {
	Members    []membership.Member `json:"members"`
	NextCursor string              `json:"next_cursor,omitempty"`
}

// CreateInvitationResult returns the persisted invitation metadata and the
// one-time raw invitation token for out-of-band delivery.
type CreateInvitationResult struct {
	membership.Invitation
	InvitationToken string `json:"invitation_token"`
}

// ListMembers returns one newest-first page of organization members.
func (s *Service) ListMembers(ctx context.Context, organizationID, cursor string, pageSize int, cursorKey []byte) (MembersListResult, error) {
	resolvedSize, appErr := pageSizeOf(pageSize)
	if appErr != nil {
		return MembersListResult{}, appErr
	}
	codec, appErr := cursorCodec(cursorKey)
	if appErr != nil {
		return MembersListResult{}, appErr
	}
	fingerprint := history.Fingerprint(history.CursorMembers)
	after, appErr := decodePosition(codec, cursor, history.CursorMembers, organizationID, "", fingerprint)
	if appErr != nil {
		return MembersListResult{}, appErr
	}
	var (
		afterTime *time.Time
		afterID   string
	)
	if after != nil {
		afterTime = &after.Time
		afterID = after.ID
	}
	records, hasMore, err := membership.ListByOrgPage(ctx, s.pool, organizationID, afterTime, afterID, resolvedSize)
	if err != nil {
		return MembersListResult{}, err
	}
	res := MembersListResult{Members: records}
	if hasMore {
		last := records[len(records)-1]
		nextCursor, err := codec.Encode(history.Cursor{
			Kind:           history.CursorMembers,
			OrganizationID: organizationID,
			Filters:        fingerprint,
			Time:           last.CreatedAt.UTC(),
			ID:             last.ID,
		})
		if err != nil {
			return MembersListResult{}, internalError()
		}
		res.NextCursor = nextCursor
	}
	return res, nil
}

// CreateInvitation mints one hashed, single-use organization invitation token.
func (s *Service) CreateInvitation(ctx context.Context, identity Identity, perms HumanPermissions, meta RequestMeta, email, role string) (CreateInvitationResult, error) {
	if !perms.MembersWrite {
		return CreateInvitationResult{}, forbidden("insufficient_role", "your organization role cannot invite members")
	}
	normEmail, err := user.ValidateEmail(email)
	if err != nil {
		return CreateInvitationResult{}, fieldRejection("email", "invalid_email", "email must be a valid email address")
	}
	if !membership.ValidRole(role) {
		return CreateInvitationResult{}, fieldRejection("role", "invalid_role", "role must be one of owner, admin, member, viewer")
	}
	if role == membership.RoleOwner && !perms.ManageOwners {
		return CreateInvitationResult{}, forbidden("insufficient_role", "only organization owners can invite another owner")
	}

	rawToken, tokenHash, err := membership.GenerateInvitationToken(s.random)
	if err != nil {
		return CreateInvitationResult{}, internalError()
	}
	invID, err := s.newID()
	if err != nil {
		return CreateInvitationResult{}, internalError()
	}
	expiresAt := time.Now().UTC().Add(membership.DefaultInvitationTTL)
	actorID := identity.UserID

	var created membership.Invitation
	txErr := s.inTx(ctx, func(tx pgx.Tx) error {
		orgStatus, err := organization.Lock(ctx, tx, identity.OrganizationID)
		if err != nil {
			return err
		}
		if _, err := s.authorizeHumanInTx(ctx, tx, identity, func(_, _ apikey.Set, livePerms HumanPermissions) *HTTPError {
			if !livePerms.MembersWrite {
				return forbidden("insufficient_role", "your organization role cannot invite members")
			}
			if role == membership.RoleOwner && !livePerms.ManageOwners {
				return forbidden("insufficient_role", "only organization owners can invite another owner")
			}
			return nil
		}); err != nil {
			return err
		}
		if orgStatus == organization.StatusArchived {
			return forbidden("organization_archived", "archived organizations reject membership changes")
		}
		if orgStatus == organization.StatusSuspended {
			return forbidden("organization_suspended", "suspended organizations cannot create invitations")
		}
		if existingUser, err := user.FindByEmail(ctx, tx, normEmail); err == nil {
			if _, mErr := membership.FindByOrgAndUser(ctx, tx, identity.OrganizationID, existingUser.ID); mErr == nil {
				return conflict("member_already_exists", "this email is already a member of the organization")
			} else if !errors.Is(mErr, membership.ErrNotFound) {
				return mErr
			}
		} else if !errors.Is(err, user.ErrNotFound) {
			return err
		}
		if err := membership.RetireExpiredInvitations(ctx, tx, identity.OrganizationID, normEmail); err != nil {
			return err
		}

		inv, err := membership.InsertInvitation(ctx, tx, membership.Invitation{
			ID:              invID,
			OrganizationID:  identity.OrganizationID,
			Email:           normEmail,
			Role:            role,
			InvitedByUserID: &actorID,
			ExpiresAt:       expiresAt,
		}, tokenHash)
		if errors.Is(err, membership.ErrInvitationConflict) {
			return conflict("invitation_already_exists", "an active invitation already exists for this email")
		}
		if err != nil {
			return err
		}
		created = inv
		return s.writeAudit(ctx, tx, identity, meta, "member.invited", audit.TargetInvitation, &created.ID, map[string]any{
			"role": created.Role,
		})
	})
	if txErr != nil {
		return CreateInvitationResult{}, txErr
	}
	return CreateInvitationResult{
		Invitation:      created,
		InvitationToken: rawToken,
	}, nil
}

// AcceptInvitation validates and consumes rawToken under deterministic locking:
// organization -> invitation -> user -> membership insert.
func (s *Service) AcceptInvitation(ctx context.Context, identity Identity, meta RequestMeta, rawToken string) (membership.Member, error) {
	tokenHash, err := membership.ValidateInvitationToken(rawToken)
	if err != nil {
		return membership.Member{}, fieldRejection("token", "invalid_invitation_token", "invitation token format is invalid")
	}
	orgID, err := membership.FindInvitationOrgByTokenHash(ctx, s.pool, tokenHash)
	if errors.Is(err, membership.ErrInvitationNotFound) {
		return membership.Member{}, notFound()
	}
	if err != nil {
		return membership.Member{}, err
	}
	memberID, err := s.newID()
	if err != nil {
		return membership.Member{}, internalError()
	}
	auditID, err := s.newID()
	if err != nil {
		return membership.Member{}, internalError()
	}

	var acceptedMember membership.Member
	txErr := s.inTx(ctx, func(tx pgx.Tx) error {
		orgStatus, err := organization.Lock(ctx, tx, orgID)
		if err != nil {
			return err
		}
		inv, err := membership.FindInvitationByTokenHashForUpdate(ctx, tx, tokenHash)
		if errors.Is(err, membership.ErrInvitationNotFound) {
			return notFound()
		}
		if err != nil {
			return err
		}
		u, err := user.FindByIDForUpdate(ctx, tx, identity.UserID)
		if err != nil {
			return err
		}
		if u.Status != user.StatusActive {
			return unauthorizedSession("invalid_session", "account is not active")
		}
		// Verify normalized email ownership BEFORE exposing org or invitation lifecycle
		// states so a leaked token reveals neither org status nor invite state to another user.
		if user.NormalizeEmail(u.Email) != user.NormalizeEmail(inv.Email) {
			return forbidden("invitation_email_mismatch", "signed-in user email does not match this invitation")
		}
		if orgStatus == organization.StatusArchived {
			return forbidden("organization_archived", "archived organizations cannot accept invitations")
		}
		if orgStatus == organization.StatusSuspended {
			return forbidden("organization_suspended", "suspended organizations cannot accept invitations")
		}
		if inv.AcceptedAt != nil {
			return conflict("invitation_already_accepted", "this invitation has already been accepted")
		}
		if inv.RevokedAt != nil {
			return conflict("invitation_revoked", "this invitation has been revoked")
		}
		var dbNow time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
			return err
		}
		if !inv.ExpiresAt.After(dbNow) {
			return &HTTPError{Status: http.StatusGone, Code: "invitation_expired", Detail: "this invitation has expired"}
		}

		inserted, err := membership.InsertMember(ctx, tx, memberID, orgID, u.ID, inv.Role, inv.InvitedByUserID)
		if errors.Is(err, membership.ErrAlreadyMember) {
			return conflict("member_already_exists", "you are already a member of this organization")
		}
		if err != nil {
			return err
		}
		if _, err := membership.MarkInvitationAccepted(ctx, tx, inv.ID, u.ID); err != nil {
			return err
		}
		uid := u.ID
		if err := audit.Insert(ctx, tx, audit.Record{
			ID:             auditID,
			OrganizationID: orgID,
			ActorType:      audit.ActorUser,
			ActorID:        &uid,
			Action:         "member.joined",
			TargetType:     audit.TargetOrganizationMember,
			TargetID:       &inserted.ID,
			IP:             meta.IP,
			UserAgent:      meta.UserAgent,
			Metadata: map[string]any{
				"role":          inserted.Role,
				"invitation_id": inv.ID,
			},
		}); err != nil {
			return err
		}
		acceptedMember = inserted
		return nil
	})
	if txErr != nil {
		return membership.Member{}, txErr
	}
	return acceptedMember, nil
}

// UpdateMemberRole updates target memberID's role under organization lock while
// blocking admin privilege escalation and last-owner demotion.
func (s *Service) UpdateMemberRole(ctx context.Context, identity Identity, perms HumanPermissions, meta RequestMeta, memberID, newRole string) (membership.Member, error) {
	if !perms.MembersWrite {
		return membership.Member{}, forbidden("insufficient_role", "your organization role cannot update members")
	}
	if !canonicalUUID(memberID) {
		return membership.Member{}, notFound()
	}
	if !membership.ValidRole(newRole) {
		return membership.Member{}, fieldRejection("role", "invalid_role", "role must be one of owner, admin, member, viewer")
	}

	var updated membership.Member
	txErr := s.inTx(ctx, func(tx pgx.Tx) error {
		orgStatus, err := organization.Lock(ctx, tx, identity.OrganizationID)
		if err != nil {
			return err
		}
		var livePerms HumanPermissions
		if _, err := s.authorizeHumanInTx(ctx, tx, identity, func(_, _ apikey.Set, p HumanPermissions) *HTTPError {
			livePerms = p
			if !p.MembersWrite {
				return forbidden("insufficient_role", "your organization role cannot update members")
			}
			return nil
		}); err != nil {
			return err
		}
		if orgStatus == organization.StatusArchived {
			return forbidden("organization_archived", "archived organizations reject membership changes")
		}
		if orgStatus == organization.StatusSuspended {
			return forbidden("organization_suspended", "suspended organizations cannot modify member roles")
		}
		target, err := membership.FindByOrgAndIDForUpdate(ctx, tx, identity.OrganizationID, memberID)
		if errors.Is(err, membership.ErrNotFound) {
			return notFound()
		}
		if err != nil {
			return err
		}
		if identity.EffectiveActorType() == audit.ActorUser && !livePerms.ManageOwners &&
			(target.Role == membership.RoleOwner || newRole == membership.RoleOwner) {
			return forbidden("insufficient_role", "only organization owners can assign or modify the owner role")
		}
		if target.Role == membership.RoleOwner && newRole != membership.RoleOwner && target.UserStatus == user.StatusActive {
			owners, err := membership.CountActiveOwners(ctx, tx, identity.OrganizationID)
			if err != nil {
				return err
			}
			if owners <= 1 {
				return conflict("last_owner_protected", "cannot demote the last active owner of the organization")
			}
		}
		if target.Role == newRole {
			updated = target
			return nil
		}
		res, err := membership.UpdateRole(ctx, tx, identity.OrganizationID, memberID, newRole)
		if err != nil {
			return err
		}
		updated = res
		return s.writeAudit(ctx, tx, identity, meta, "member.role_changed", audit.TargetOrganizationMember, &updated.ID, map[string]any{
			"previous_role": target.Role,
			"new_role":      updated.Role,
		})
	})
	if txErr != nil {
		return membership.Member{}, txErr
	}
	return updated, nil
}

// RemoveMember removes memberID from the organization under organization lock,
// blocking last-owner removal and clearing stale session active_organization_id.
func (s *Service) RemoveMember(ctx context.Context, identity Identity, perms HumanPermissions, meta RequestMeta, memberID string) error {
	if !perms.MembersWrite {
		return forbidden("insufficient_role", "your organization role cannot remove members")
	}
	if !canonicalUUID(memberID) {
		return notFound()
	}

	return s.inTx(ctx, func(tx pgx.Tx) error {
		orgStatus, err := organization.Lock(ctx, tx, identity.OrganizationID)
		if err != nil {
			return err
		}
		var livePerms HumanPermissions
		if _, err := s.authorizeHumanInTx(ctx, tx, identity, func(_, _ apikey.Set, p HumanPermissions) *HTTPError {
			livePerms = p
			if !p.MembersWrite {
				return forbidden("insufficient_role", "your organization role cannot remove members")
			}
			return nil
		}); err != nil {
			return err
		}
		if orgStatus == organization.StatusArchived {
			return forbidden("organization_archived", "archived organizations reject membership changes")
		}
		target, err := membership.FindByOrgAndIDForUpdate(ctx, tx, identity.OrganizationID, memberID)
		if errors.Is(err, membership.ErrNotFound) {
			return notFound()
		}
		if err != nil {
			return err
		}
		if identity.EffectiveActorType() == audit.ActorUser && !livePerms.ManageOwners && target.Role == membership.RoleOwner {
			return forbidden("insufficient_role", "only organization owners can remove an owner")
		}
		if target.Role == membership.RoleOwner && target.UserStatus == user.StatusActive {
			owners, err := membership.CountActiveOwners(ctx, tx, identity.OrganizationID)
			if err != nil {
				return err
			}
			if owners <= 1 {
				return conflict("last_owner_protected", "cannot remove the last active owner of the organization")
			}
		}
		if _, err := membership.DeleteMember(ctx, tx, identity.OrganizationID, memberID); err != nil {
			return err
		}
		if err := session.ClearActiveOrganization(ctx, tx, target.UserID, identity.OrganizationID); err != nil {
			return err
		}
		return s.writeAudit(ctx, tx, identity, meta, "member.removed", audit.TargetOrganizationMember, &target.ID, map[string]any{
			"role": target.Role,
		})
	})
}
