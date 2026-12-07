package management

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/user"
)

// HumanPermissions represents human-only organization governance capabilities
// not shared with machine API keys.
type HumanPermissions struct {
	MembersRead  bool
	MembersWrite bool
	ManageOwners bool
}

type roleCapability struct {
	routeScopes  apikey.Set
	maxKeyScopes apikey.Set
	humanPerms   HumanPermissions
}

var rolePolicyMatrix = map[string]roleCapability{
	membership.RoleOwner: {
		routeScopes: mustParseScopes(
			apikey.ScopeEndpointsRead,
			apikey.ScopeEndpointsWrite,
			apikey.ScopeSecretsRotate,
			apikey.ScopeBillingRead,
			apikey.ScopeBillingWrite,
			apikey.ScopeDeliveriesRead,
			apikey.ScopeDeliveriesRetry,
			apikey.ScopeOperationsRead,
			apikey.ScopeAuditRead,
			apikey.ScopeAPIKeysRead,
			apikey.ScopeAPIKeysWrite,
		),
		maxKeyScopes: mustParseScopes(
			apikey.ScopeEventsWrite,
			apikey.ScopeEndpointsRead,
			apikey.ScopeEndpointsWrite,
			apikey.ScopeSecretsRotate,
			apikey.ScopeBillingRead,
			apikey.ScopeBillingWrite,
			apikey.ScopeDeliveriesRead,
			apikey.ScopeDeliveriesRetry,
			apikey.ScopeOperationsRead,
			apikey.ScopeAuditRead,
			apikey.ScopeAPIKeysRead,
			apikey.ScopeAPIKeysWrite,
		),
		humanPerms: HumanPermissions{
			MembersRead:  true,
			MembersWrite: true,
			ManageOwners: true,
		},
	},
	membership.RoleAdmin: {
		routeScopes: mustParseScopes(
			apikey.ScopeEndpointsRead,
			apikey.ScopeEndpointsWrite,
			apikey.ScopeSecretsRotate,
			apikey.ScopeBillingRead,
			apikey.ScopeBillingWrite,
			apikey.ScopeDeliveriesRead,
			apikey.ScopeDeliveriesRetry,
			apikey.ScopeOperationsRead,
			apikey.ScopeAuditRead,
			apikey.ScopeAPIKeysRead,
			apikey.ScopeAPIKeysWrite,
		),
		maxKeyScopes: mustParseScopes(
			apikey.ScopeEventsWrite,
			apikey.ScopeEndpointsRead,
			apikey.ScopeEndpointsWrite,
			apikey.ScopeSecretsRotate,
			apikey.ScopeBillingRead,
			apikey.ScopeBillingWrite,
			apikey.ScopeDeliveriesRead,
			apikey.ScopeDeliveriesRetry,
			apikey.ScopeOperationsRead,
			apikey.ScopeAuditRead,
			apikey.ScopeAPIKeysRead,
			apikey.ScopeAPIKeysWrite,
		),
		humanPerms: HumanPermissions{
			MembersRead:  true,
			MembersWrite: true,
			ManageOwners: false,
		},
	},
	// membership.RoleMember maps to Developer-equivalent capabilities (OD-16E-3 B).
	membership.RoleMember: {
		routeScopes: mustParseScopes(
			apikey.ScopeEndpointsRead,
			apikey.ScopeEndpointsWrite,
			apikey.ScopeDeliveriesRead,
			apikey.ScopeDeliveriesRetry,
			apikey.ScopeOperationsRead,
			apikey.ScopeBillingRead,
			apikey.ScopeAPIKeysRead,
		),
		maxKeyScopes: apikey.Set{},
		humanPerms: HumanPermissions{
			MembersRead: true,
		},
	},
	membership.RoleViewer: {
		routeScopes: mustParseScopes(
			apikey.ScopeEndpointsRead,
			apikey.ScopeDeliveriesRead,
			apikey.ScopeOperationsRead,
			apikey.ScopeBillingRead,
			apikey.ScopeAPIKeysRead,
		),
		maxKeyScopes: apikey.Set{},
		humanPerms: HumanPermissions{
			MembersRead: true,
		},
	},
}

func mustParseScopes(scopes ...string) apikey.Set {
	set, err := apikey.ParseStrict(scopes)
	if err != nil {
		panic(err)
	}
	return set
}

// RolePolicy returns the fail-closed route capability set, API-key minting
// ceiling, and human membership permissions for an organization role.
func RolePolicy(role string) (routeScopes apikey.Set, maxKeyScopes apikey.Set, perms HumanPermissions) {
	entry, ok := rolePolicyMatrix[role]
	if !ok {
		return apikey.Set{}, apikey.Set{}, HumanPermissions{}
	}
	return entry.routeScopes, entry.maxKeyScopes, entry.humanPerms
}

// authorizeHumanInTx revalidates the acting human user's live membership, active
// status, and RolePolicy capabilities inside an organization-locked transaction.
// Machine API-key and service identities bypass membership checks unchanged.
func (s *Service) authorizeHumanInTx(
	ctx context.Context,
	tx pgx.Tx,
	identity Identity,
	check func(routeScopes apikey.Set, maxKeyScopes apikey.Set, perms HumanPermissions) *HTTPError,
) (membership.Member, error) {
	if identity.EffectiveActorType() != audit.ActorUser {
		return membership.Member{}, nil
	}
	if !canonicalUUID(identity.UserID) {
		return membership.Member{}, notFound()
	}
	actor, err := membership.FindByOrgAndUser(ctx, tx, identity.OrganizationID, identity.UserID)
	if errors.Is(err, membership.ErrNotFound) {
		return membership.Member{}, notFound()
	}
	if err != nil {
		return membership.Member{}, err
	}
	if actor.UserStatus != user.StatusActive {
		return membership.Member{}, unauthorizedSession("invalid_session", "account is no longer active")
	}
	routeScopes, maxKeyScopes, perms := RolePolicy(actor.Role)
	if check != nil {
		if httpErr := check(routeScopes, maxKeyScopes, perms); httpErr != nil {
			return membership.Member{}, httpErr
		}
	}
	return actor, nil
}

func (s *Service) authorizeHumanScopeInTx(
	ctx context.Context,
	tx pgx.Tx,
	identity Identity,
	allow func(apikey.Set) bool,
) error {
	_, err := s.authorizeHumanInTx(ctx, tx, identity, func(routeScopes, _ apikey.Set, _ HumanPermissions) *HTTPError {
		if !allow(routeScopes) {
			return insufficientScope()
		}
		return nil
	})
	return err
}
