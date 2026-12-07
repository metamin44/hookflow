// Package membership owns organization_members, organization_invitations,
// role validation, deterministic multi-organization locking, and last-owner checks.
package membership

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

// Approved database role values in organization_members and organization_invitations (OD-16E-3 B).
const (
	RoleOwner  = "owner"
	RoleAdmin  = "admin"
	RoleMember = "member" // Developer-equivalent capability set.
	RoleViewer = "viewer"
)

// Invitation token shape and default lifetime.
const (
	InvitationTokenPrefix = "hfinv_"
	InvitationTokenBytes  = 32
	invEncLen             = 43
	InvitationTokenLength = len(InvitationTokenPrefix) + invEncLen
	DefaultInvitationTTL  = 72 * time.Hour
)

// Domain errors.
var (
	ErrNotFound               = errors.New("organization member not found")
	ErrInvitationNotFound     = errors.New("invitation not found")
	ErrAlreadyMember          = errors.New("user is already a member of this organization")
	ErrInvitationConflict     = errors.New("an active invitation already exists for this email")
	ErrInvalidRole            = errors.New("role must be one of owner, admin, member, viewer")
	ErrInvalidInvitationToken = errors.New("invitation token is invalid")
	ErrLastOwnerProtected     = errors.New("cannot remove or demote the last active owner of an organization")
)

// ValidRole reports whether role is one of owner, admin, member, viewer.
func ValidRole(role string) bool {
	switch role {
	case RoleOwner, RoleAdmin, RoleMember, RoleViewer:
		return true
	default:
		return false
	}
}

// Member represents an organization_members row joined with non-secret user info.
type Member struct {
	ID             string    `json:"id"`
	OrganizationID string    `json:"organization_id"`
	UserID         string    `json:"user_id"`
	Email          string    `json:"email"`
	Name           string    `json:"name"`
	UserStatus     string    `json:"user_status"`
	Role           string    `json:"role"`
	InvitedBy      *string   `json:"invited_by,omitempty"`
	JoinedAt       time.Time `json:"joined_at"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// UserOrganization describes one organization membership for /v1/auth/me.
type UserOrganization struct {
	OrganizationID     string `json:"organization_id"`
	OrganizationName   string `json:"organization_name"`
	OrganizationStatus string `json:"organization_status"`
	MemberID           string `json:"member_id"`
	Role               string `json:"role"`
}

// AuthMembership holds live membership + org state for per-request validation.
type AuthMembership struct {
	MemberID           string
	OrganizationID     string
	OrganizationStatus string
	Role               string
}

// Invitation represents one organization_invitations row.
type Invitation struct {
	ID               string     `json:"id"`
	OrganizationID   string     `json:"organization_id"`
	Email            string     `json:"email"`
	Role             string     `json:"role"`
	InvitedByUserID  *string    `json:"invited_by_user_id,omitempty"`
	AcceptedByUserID *string    `json:"accepted_by_user_id,omitempty"`
	ExpiresAt        time.Time  `json:"expires_at"`
	AcceptedAt       *time.Time `json:"accepted_at,omitempty"`
	RevokedAt        *time.Time `json:"revoked_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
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

// GenerateInvitationToken produces a 256-bit invitation token and SHA-256 digest.
func GenerateInvitationToken(reader io.Reader) (rawToken string, hash []byte, err error) {
	if reader == nil {
		reader = rand.Reader
	}
	payload := make([]byte, InvitationTokenBytes)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return "", nil, fmt.Errorf("generate invitation token: %w", err)
	}
	rawToken = InvitationTokenPrefix + base64.RawURLEncoding.EncodeToString(payload)
	sum := sha256.Sum256([]byte(rawToken))
	return rawToken, sum[:], nil
}

// ValidateInvitationToken verifies invitation token format and returns its SHA-256 digest.
func ValidateInvitationToken(rawToken string) ([]byte, error) {
	if len(rawToken) != InvitationTokenLength || !strings.HasPrefix(rawToken, InvitationTokenPrefix) {
		return nil, ErrInvalidInvitationToken
	}
	body := rawToken[len(InvitationTokenPrefix):]
	for i := 0; i < len(body); i++ {
		b := body[i]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
			b == '-' || b == '_' {
			continue
		}
		return nil, ErrInvalidInvitationToken
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(body)
	if err != nil || len(decoded) != InvitationTokenBytes {
		return nil, ErrInvalidInvitationToken
	}
	if base64.RawURLEncoding.EncodeToString(decoded) != body {
		return nil, ErrInvalidInvitationToken
	}
	sum := sha256.Sum256([]byte(rawToken))
	return sum[:], nil
}

// FindAuthMembership returns live membership + organization status for userID in organizationID.
func FindAuthMembership(ctx context.Context, q Querier, organizationID, userID string) (AuthMembership, error) {
	const query = `SELECT m.id::text, o.id::text, o.status, m.role
		FROM organization_members m
		JOIN organizations o ON o.id = m.organization_id
		WHERE m.organization_id = $1::uuid AND m.user_id = $2::uuid`
	var out AuthMembership
	err := q.QueryRow(ctx, query, organizationID, userID).Scan(
		&out.MemberID, &out.OrganizationID, &out.OrganizationStatus, &out.Role,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthMembership{}, ErrNotFound
	}
	if err != nil {
		return AuthMembership{}, fmt.Errorf("load auth membership: %w", err)
	}
	return out, nil
}

// ListByUser returns all organizations a user belongs to, sorted by name/id.
func ListByUser(ctx context.Context, q Querier, userID string) ([]UserOrganization, error) {
	const query = `SELECT o.id::text, o.name, o.status, m.id::text, m.role
		FROM organization_members m
		JOIN organizations o ON o.id = m.organization_id
		WHERE m.user_id = $1::uuid
		ORDER BY o.name ASC, o.id ASC`
	rows, err := q.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("list user organizations: %w", err)
	}
	defer rows.Close()
	out := make([]UserOrganization, 0)
	for rows.Next() {
		var item UserOrganization
		if err := rows.Scan(&item.OrganizationID, &item.OrganizationName, &item.OrganizationStatus, &item.MemberID, &item.Role); err != nil {
			return nil, fmt.Errorf("scan user organization: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate user organizations: %w", err)
	}
	return out, nil
}

const memberJoinColumns = `m.id::text, m.organization_id::text, m.user_id::text,
	u.email, u.name, u.status, m.role, m.invited_by::text, m.joined_at, m.created_at, m.updated_at`

func scanMember(row pgx.Row) (Member, error) {
	var m Member
	err := row.Scan(
		&m.ID, &m.OrganizationID, &m.UserID,
		&m.Email, &m.Name, &m.UserStatus, &m.Role, &m.InvitedBy,
		&m.JoinedAt, &m.CreatedAt, &m.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Member{}, ErrNotFound
	}
	if err != nil {
		return Member{}, err
	}
	return m, nil
}

// FindByOrgAndIDForUpdate locks and loads a member within organizationID.
func FindByOrgAndIDForUpdate(ctx context.Context, q Querier, organizationID, memberID string) (Member, error) {
	const query = `SELECT ` + memberJoinColumns + `
		FROM organization_members m
		JOIN users u ON u.id = m.user_id
		WHERE m.organization_id = $1::uuid AND m.id = $2::uuid
		FOR UPDATE OF m`
	m, err := scanMember(q.QueryRow(ctx, query, organizationID, memberID))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Member{}, fmt.Errorf("lock member: %w", err)
	}
	return m, err
}

// FindByOrgAndUser loads membership for (organizationID, userID).
func FindByOrgAndUser(ctx context.Context, q Querier, organizationID, userID string) (Member, error) {
	const query = `SELECT ` + memberJoinColumns + `
		FROM organization_members m
		JOIN users u ON u.id = m.user_id
		WHERE m.organization_id = $1::uuid AND m.user_id = $2::uuid`
	m, err := scanMember(q.QueryRow(ctx, query, organizationID, userID))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Member{}, fmt.Errorf("find member by user: %w", err)
	}
	return m, err
}

// ListByOrgPage returns one newest-first keyset page of organization members.
func ListByOrgPage(ctx context.Context, q Querier, organizationID string, afterTime *time.Time, afterID string, pageSize int) ([]Member, bool, error) {
	query := `SELECT ` + memberJoinColumns + `
		FROM organization_members m
		JOIN users u ON u.id = m.user_id
		WHERE m.organization_id = $1::uuid`
	args := []any{organizationID}
	if afterTime != nil {
		query += ` AND (m.created_at, m.id) < ($2::timestamptz, $3::uuid)`
		args = append(args, afterTime.UTC(), afterID)
		query += ` ORDER BY m.created_at DESC, m.id DESC LIMIT $4`
		args = append(args, pageSize+1)
	} else {
		query += ` ORDER BY m.created_at DESC, m.id DESC LIMIT $2`
		args = append(args, pageSize+1)
	}
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("list members page: %w", err)
	}
	defer rows.Close()
	list := make([]Member, 0, pageSize+1)
	for rows.Next() {
		var m Member
		if err := rows.Scan(
			&m.ID, &m.OrganizationID, &m.UserID,
			&m.Email, &m.Name, &m.UserStatus, &m.Role, &m.InvitedBy,
			&m.JoinedAt, &m.CreatedAt, &m.UpdatedAt,
		); err != nil {
			return nil, false, fmt.Errorf("scan member: %w", err)
		}
		list = append(list, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate members page: %w", err)
	}
	hasMore := len(list) > pageSize
	if hasMore {
		list = list[:pageSize]
	}
	return list, hasMore, nil
}

// CountActiveOwners counts owner memberships in organizationID whose user
// account is currently active (not disabled). Used inside transactions holding
// organization.Lock to guarantee last-owner protection.
func CountActiveOwners(ctx context.Context, q Querier, organizationID string) (int, error) {
	const query = `SELECT count(*)
		FROM organization_members m
		JOIN users u ON u.id = m.user_id
		WHERE m.organization_id = $1::uuid
		  AND m.role = 'owner'
		  AND u.status = 'active'`
	var count int
	if err := q.QueryRow(ctx, query, organizationID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active owners: %w", err)
	}
	return count, nil
}

// LockedOrgMembership captures an organization locked in deterministic sorted order.
type LockedOrgMembership struct {
	OrganizationID     string
	OrganizationStatus string
	Role               string
}

// LockUserOrganizations locks all organizations where userID holds membership
// in ascending organization UUID order (FOR NO KEY UPDATE OF o) to avoid deadlocks
// when disabling or modifying multi-organization users.
func LockUserOrganizations(ctx context.Context, q Querier, userID string) ([]LockedOrgMembership, error) {
	const query = `SELECT o.id::text, o.status, m.role
		FROM organization_members m
		JOIN organizations o ON o.id = m.organization_id
		WHERE m.user_id = $1::uuid
		ORDER BY o.id ASC
		FOR NO KEY UPDATE OF o`
	rows, err := q.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("lock user organizations: %w", err)
	}
	defer rows.Close()
	var out []LockedOrgMembership
	for rows.Next() {
		var item LockedOrgMembership
		if err := rows.Scan(&item.OrganizationID, &item.OrganizationStatus, &item.Role); err != nil {
			return nil, fmt.Errorf("scan locked user organization: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate locked user organizations: %w", err)
	}
	return out, nil
}

// ListOrgRolesByUser returns all organization memberships for userID ordered by
// ascending organization UUID without taking additional row locks. Used after
// locking organizations and user to verify the membership set did not change.
func ListOrgRolesByUser(ctx context.Context, q Querier, userID string) ([]LockedOrgMembership, error) {
	const query = `SELECT o.id::text, o.status, m.role
		FROM organization_members m
		JOIN organizations o ON o.id = m.organization_id
		WHERE m.user_id = $1::uuid
		ORDER BY o.id ASC`
	rows, err := q.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("list user organization roles: %w", err)
	}
	defer rows.Close()
	var out []LockedOrgMembership
	for rows.Next() {
		var item LockedOrgMembership
		if err := rows.Scan(&item.OrganizationID, &item.OrganizationStatus, &item.Role); err != nil {
			return nil, fmt.Errorf("scan user organization role: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate user organization roles: %w", err)
	}
	return out, nil
}

// InsertMember adds a member to organizationID inside q.
func InsertMember(ctx context.Context, q Querier, id, organizationID, userID, role string, invitedBy *string) (Member, error) {
	if !ValidRole(role) {
		return Member{}, ErrInvalidRole
	}
	const stmt = `WITH ins AS (
			INSERT INTO organization_members (id, organization_id, user_id, role, invited_by)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5::uuid)
			RETURNING id, organization_id, user_id, role, invited_by, joined_at, created_at, updated_at
		)
		SELECT ins.id::text, ins.organization_id::text, ins.user_id::text,
			u.email, u.name, u.status, ins.role, ins.invited_by::text, ins.joined_at, ins.created_at, ins.updated_at
		FROM ins JOIN users u ON u.id = ins.user_id`
	m, err := scanMember(q.QueryRow(ctx, stmt, id, organizationID, userID, role, invitedBy))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Member{}, ErrAlreadyMember
		}
		return Member{}, fmt.Errorf("insert organization member: %w", err)
	}
	return m, nil
}

// UpdateRole changes the role of memberID within organizationID.
func UpdateRole(ctx context.Context, q Querier, organizationID, memberID, role string) (Member, error) {
	if !ValidRole(role) {
		return Member{}, ErrInvalidRole
	}
	const stmt = `WITH upd AS (
			UPDATE organization_members
			SET role = $3, updated_at = now()
			WHERE organization_id = $1::uuid AND id = $2::uuid
			RETURNING id, organization_id, user_id, role, invited_by, joined_at, created_at, updated_at
		)
		SELECT upd.id::text, upd.organization_id::text, upd.user_id::text,
			u.email, u.name, u.status, upd.role, upd.invited_by::text, upd.joined_at, upd.created_at, upd.updated_at
		FROM upd JOIN users u ON u.id = upd.user_id`
	m, err := scanMember(q.QueryRow(ctx, stmt, organizationID, memberID, role))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Member{}, fmt.Errorf("update member role: %w", err)
	}
	return m, err
}

// DeleteMember removes memberID from organizationID.
func DeleteMember(ctx context.Context, exec Execer, organizationID, memberID string) (bool, error) {
	const stmt = `DELETE FROM organization_members WHERE organization_id = $1::uuid AND id = $2::uuid`
	tag, err := exec.Exec(ctx, stmt, organizationID, memberID)
	if err != nil {
		return false, fmt.Errorf("delete organization member: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

const invitationColumns = `id::text, organization_id::text, email, role,
	invited_by_user_id::text, accepted_by_user_id::text, expires_at, accepted_at, revoked_at, created_at`

func scanInvitation(row pgx.Row) (Invitation, error) {
	var inv Invitation
	err := row.Scan(
		&inv.ID, &inv.OrganizationID, &inv.Email, &inv.Role,
		&inv.InvitedByUserID, &inv.AcceptedByUserID, &inv.ExpiresAt,
		&inv.AcceptedAt, &inv.RevokedAt, &inv.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Invitation{}, ErrInvitationNotFound
	}
	if err != nil {
		return Invitation{}, err
	}
	return inv, nil
}

// InsertInvitation records a hashed invitation inside q.
func InsertInvitation(ctx context.Context, q Querier, inv Invitation, tokenHash []byte) (Invitation, error) {
	if !ValidRole(inv.Role) {
		return Invitation{}, ErrInvalidRole
	}
	const stmt = `INSERT INTO organization_invitations
		(id, organization_id, email, role, token_hash, invited_by_user_id, expires_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6::uuid, $7)
		RETURNING ` + invitationColumns
	out, err := scanInvitation(q.QueryRow(ctx, stmt,
		inv.ID, inv.OrganizationID, strings.ToLower(strings.TrimSpace(inv.Email)),
		inv.Role, tokenHash, inv.InvitedByUserID, inv.ExpiresAt.UTC(),
	))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Invitation{}, ErrInvitationConflict
		}
		return Invitation{}, fmt.Errorf("insert organization invitation: %w", err)
	}
	return out, nil
}

// FindInvitationOrgByTokenHash returns the organizationID of an invitation by
// its token hash without taking row locks so callers can lock organization first.
func FindInvitationOrgByTokenHash(ctx context.Context, q Querier, tokenHash []byte) (string, error) {
	const query = `SELECT organization_id::text FROM organization_invitations WHERE token_hash = $1`
	var orgID string
	err := q.QueryRow(ctx, query, tokenHash).Scan(&orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvitationNotFound
	}
	if err != nil {
		return "", fmt.Errorf("lookup invitation organization: %w", err)
	}
	return orgID, nil
}

// FindInvitationByTokenHashForUpdate locks and loads an invitation by token hash.
func FindInvitationByTokenHashForUpdate(ctx context.Context, q Querier, tokenHash []byte) (Invitation, error) {
	const query = `SELECT ` + invitationColumns + `
		FROM organization_invitations
		WHERE token_hash = $1
		FOR UPDATE`
	inv, err := scanInvitation(q.QueryRow(ctx, query, tokenHash))
	if err != nil && !errors.Is(err, ErrInvitationNotFound) {
		return Invitation{}, fmt.Errorf("lock invitation by token hash: %w", err)
	}
	return inv, err
}

// MarkInvitationAccepted marks a live invitation as accepted by userID.
func MarkInvitationAccepted(ctx context.Context, q Querier, invitationID, userID string) (Invitation, error) {
	const stmt = `UPDATE organization_invitations
		SET accepted_at = now(), accepted_by_user_id = $2::uuid
		WHERE id = $1::uuid AND accepted_at IS NULL AND revoked_at IS NULL
		RETURNING ` + invitationColumns
	inv, err := scanInvitation(q.QueryRow(ctx, stmt, invitationID, userID))
	if err != nil && !errors.Is(err, ErrInvitationNotFound) {
		return Invitation{}, fmt.Errorf("mark invitation accepted: %w", err)
	}
	return inv, err
}

// RetireExpiredInvitations marks any expired, unaccepted, unrevoked invitation
// for (organizationID, lower(normalizedEmail)) as revoked so the email can be
// cleanly re-invited without waiting for background retention deletion.
func RetireExpiredInvitations(ctx context.Context, exec Execer, organizationID, normalizedEmail string) error {
	if exec == nil {
		return nil
	}
	const stmt = `UPDATE organization_invitations
		SET revoked_at = now()
		WHERE organization_id = $1::uuid
		  AND lower(email) = $2
		  AND accepted_at IS NULL
		  AND revoked_at IS NULL
		  AND expires_at <= now()`
	if _, err := exec.Exec(ctx, stmt, organizationID, strings.ToLower(strings.TrimSpace(normalizedEmail))); err != nil {
		return fmt.Errorf("retire expired invitations: %w", err)
	}
	return nil
}
