// Command identity is the operator CLI for HookFlow human identity bootstrap
// and out-of-band account recovery (bootstrap-owner, reset-password, set-status).
// It never logs passwords or password hashes, and prints an auto-generated
// initial/recovery password exactly once when -password-stdin is not supplied.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/organization"
	"github.com/metamin44/hookflow/internal/modules/session"
	"github.com/metamin44/hookflow/internal/modules/user"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/database"
	"github.com/metamin44/hookflow/internal/platform/id"
	"github.com/metamin44/hookflow/internal/platform/phc"
	"github.com/metamin44/hookflow/internal/platform/secrets"
)

const usage = `usage: identity <command> [flags]

commands:
  bootstrap-owner  -organization <uuid> -email <email> -name <name> [-password-stdin]
  reset-password   -email <email> [-password-stdin] [-unlock]
  set-status       -email <email> -status <active|disabled>
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, defaultDependencies()); err != nil {
		fmt.Fprintf(os.Stderr, "identity: %v\n", err)
		os.Exit(1)
	}
}

type txRunner interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

type dependencies struct {
	loadConfig func() (config.Config, error)
	newPool    func(context.Context, config.Database) (interface {
		Raw() txRunner
		Close()
	}, error)
	random io.Reader
	newID  func() (string, error)
}

func defaultDependencies() dependencies {
	return dependencies{
		loadConfig: config.Load,
		newPool: func(ctx context.Context, cfg config.Database) (interface {
			Raw() txRunner
			Close()
		}, error) {
			p, err := database.NewPool(ctx, cfg)
			if err != nil {
				return nil, err
			}
			return poolAdapter{p: p}, nil
		},
		random: secrets.DefaultReader(),
		newID:  id.NewV7,
	}
}

type poolAdapter struct{ p *database.Pool }

func (a poolAdapter) Raw() txRunner { return a.p.Raw() }
func (a poolAdapter) Close()        { a.p.Close() }

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, deps dependencies) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return errors.New("a command is required")
	}
	command := args[0]
	switch command {
	case "bootstrap-owner", "reset-password", "set-status":
	default:
		_, _ = fmt.Fprint(stderr, usage)
		return fmt.Errorf("unknown command %q", command)
	}

	cfg, err := deps.loadConfig()
	if err != nil {
		return fmt.Errorf("load database configuration: %w", err)
	}
	pool, err := deps.newPool(ctx, cfg.Database)
	if err != nil {
		return fmt.Errorf("initialize PostgreSQL: %w", err)
	}
	defer pool.Close()

	svc := &operatorService{
		db:     pool.Raw(),
		random: deps.random,
		newID:  deps.newID,
	}
	switch command {
	case "bootstrap-owner":
		return runBootstrapOwner(ctx, args[1:], stdin, stdout, stderr, svc)
	case "reset-password":
		return runResetPassword(ctx, args[1:], stdin, stdout, stderr, svc)
	default:
		return runSetStatus(ctx, args[1:], stdout, stderr, svc)
	}
}

type operatorService struct {
	db     txRunner
	random io.Reader
	newID  func() (string, error)
}

func (s *operatorService) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin identity transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit identity transaction: %w", err)
	}
	return nil
}

func runBootstrapOwner(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, svc *operatorService) error {
	fs := flag.NewFlagSet("bootstrap-owner", flag.ContinueOnError)
	fs.SetOutput(stderr)
	orgFlag := fs.String("organization", "", "organization UUID")
	emailFlag := fs.String("email", "", "owner email address")
	nameFlag := fs.String("name", "", "owner display name")
	passwordStdin := fs.Bool("password-stdin", false, "read password line from stdin")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *orgFlag == "" || *emailFlag == "" || *nameFlag == "" {
		return errors.New("bootstrap-owner requires -organization, -email, and -name")
	}
	if _, err := secrets.ParseUUID(*orgFlag); err != nil {
		return errors.New("invalid -organization UUID")
	}
	email, err := user.ValidateEmail(*emailFlag)
	if err != nil {
		return err
	}
	name, err := user.ValidateName(*nameFlag)
	if err != nil {
		return err
	}
	password, generated, err := resolvePassword(*passwordStdin, stdin, svc.random)
	if err != nil {
		return err
	}
	hash, err := phc.HashWithReader(password, svc.random)
	if err != nil {
		return err
	}

	var userOut user.Record
	var memberOut membership.Member
	txErr := svc.inTx(ctx, func(tx pgx.Tx) error {
		orgStatus, err := organization.Lock(ctx, tx, *orgFlag)
		if err != nil {
			return err
		}
		if orgStatus == organization.StatusArchived {
			return errors.New("cannot bootstrap owner on an archived organization")
		}
		u, err := user.FindByEmailForUpdate(ctx, tx, email)
		switch {
		case errors.Is(err, user.ErrNotFound):
			uid, idErr := svc.newID()
			if idErr != nil {
				return idErr
			}
			active := user.StatusActive
			u, err = user.Insert(ctx, tx, user.Record{
				ID:           uid,
				Email:        email,
				Name:         name,
				PasswordHash: &hash,
				Status:       active,
			})
			if err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if u.Status == user.StatusDisabled {
				return errors.New("cannot bootstrap disabled user; enable user via set-status first")
			}
			active := user.StatusActive
			u, err = user.UpdatePassword(ctx, tx, u.ID, hash, &active)
			if err != nil {
				return err
			}
			if err := session.RevokeAllByUser(ctx, tx, u.ID); err != nil {
				return err
			}
		}
		userOut = u
		existing, mErr := membership.FindByOrgAndUser(ctx, tx, *orgFlag, u.ID)
		switch {
		case errors.Is(mErr, membership.ErrNotFound):
			mid, idErr := svc.newID()
			if idErr != nil {
				return idErr
			}
			memberOut, err = membership.InsertMember(ctx, tx, mid, *orgFlag, u.ID, membership.RoleOwner, nil)
			if err != nil {
				return err
			}
		case mErr != nil:
			return mErr
		case existing.Role != membership.RoleOwner:
			memberOut, err = membership.UpdateRole(ctx, tx, *orgFlag, existing.ID, membership.RoleOwner)
			if err != nil {
				return err
			}
		default:
			memberOut = existing
		}
		if err := writeAuditEvent(ctx, tx, svc.newID, *orgFlag, "member.bootstrapped_owner", audit.TargetOrganizationMember, memberOut.ID, map[string]any{
			"role": membership.RoleOwner,
		}); err != nil {
			return err
		}
		return writeSecurityEvent(ctx, tx, svc.newID, &u.ID, "identity.bootstrap_owner", user.OutcomeSuccess, map[string]any{
			"organization_id": *orgFlag,
		})
	})
	if txErr != nil {
		return txErr
	}
	if _, err := fmt.Fprintf(stdout, "user_id: %s\nmember_id: %s\norganization_id: %s\nemail: %s\nrole: %s\n",
		userOut.ID, memberOut.ID, *orgFlag, userOut.Email, memberOut.Role); err != nil {
		return err
	}
	if generated != "" {
		if _, err := fmt.Fprintf(stdout, "temporary_password: %s\n", generated); err != nil {
			return err
		}
	}
	return nil
}

func runResetPassword(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, svc *operatorService) error {
	fs := flag.NewFlagSet("reset-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	emailFlag := fs.String("email", "", "user email address")
	passwordStdin := fs.Bool("password-stdin", false, "read new password line from stdin")
	unlockFlag := fs.Bool("unlock", false, "also reactivate an invited or disabled user account")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *emailFlag == "" {
		return errors.New("reset-password requires -email")
	}
	email, err := user.ValidateEmail(*emailFlag)
	if err != nil {
		return err
	}
	password, generated, err := resolvePassword(*passwordStdin, stdin, svc.random)
	if err != nil {
		return err
	}
	hash, err := phc.HashWithReader(password, svc.random)
	if err != nil {
		return err
	}

	var updated user.Record
	txErr := svc.inTx(ctx, func(tx pgx.Tx) error {
		u, err := user.FindByEmailForUpdate(ctx, tx, email)
		if err != nil {
			return err
		}
		if u.Status == user.StatusDisabled && !*unlockFlag {
			return errors.New("user is disabled; pass -unlock to re-enable while resetting password")
		}
		var newStatus *string
		if *unlockFlag || u.Status == user.StatusInvited {
			active := user.StatusActive
			newStatus = &active
		}
		updated, err = user.UpdatePassword(ctx, tx, u.ID, hash, newStatus)
		if err != nil {
			return err
		}
		if err := session.RevokeAllByUser(ctx, tx, u.ID); err != nil {
			return err
		}
		return writeSecurityEvent(ctx, tx, svc.newID, &u.ID, "password.operator_reset", user.OutcomeSuccess, map[string]any{
			"unlocked": *unlockFlag,
		})
	})
	if txErr != nil {
		return txErr
	}
	if _, err := fmt.Fprintf(stdout, "user_id: %s\nemail: %s\nstatus: %s\nupdated_at: %s\n",
		updated.ID, updated.Email, updated.Status, updated.UpdatedAt.UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	if generated != "" {
		if _, err := fmt.Fprintf(stdout, "temporary_password: %s\n", generated); err != nil {
			return err
		}
	}
	return nil
}

const maxSetStatusLockRetries = 5

var errMembershipSetChanged = errors.New("user organization memberships changed concurrently; retry")

func sameLockedOrgSet(a, b []membership.LockedOrgMembership) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].OrganizationID != b[i].OrganizationID ||
			a[i].Role != b[i].Role ||
			a[i].OrganizationStatus != b[i].OrganizationStatus {
			return false
		}
	}
	return true
}

func runSetStatus(ctx context.Context, args []string, stdout, stderr io.Writer, svc *operatorService) error {
	fs := flag.NewFlagSet("set-status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	emailFlag := fs.String("email", "", "user email address")
	statusFlag := fs.String("status", "", "target status: active or disabled")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *emailFlag == "" || (*statusFlag != user.StatusActive && *statusFlag != user.StatusDisabled) {
		return errors.New("set-status requires -email and -status (active or disabled)")
	}
	email, err := user.ValidateEmail(*emailFlag)
	if err != nil {
		return err
	}

	var updated user.Record
	if *statusFlag == user.StatusActive {
		txErr := svc.inTx(ctx, func(tx pgx.Tx) error {
			u, err := user.FindByEmailForUpdate(ctx, tx, email)
			if err != nil {
				return err
			}
			updated, err = user.UpdateStatus(ctx, tx, u.ID, *statusFlag)
			if err != nil {
				return err
			}
			return writeSecurityEvent(ctx, tx, svc.newID, &u.ID, "user.status_changed", user.OutcomeSuccess, map[string]any{
				"status": *statusFlag,
			})
		})
		if txErr != nil {
			return txErr
		}
		_, err = fmt.Fprintf(stdout, "user_id: %s\nemail: %s\nstatus: %s\n", updated.ID, updated.Email, updated.Status)
		return err
	}

	// Canonical lock order when disabling a user:
	//   organizations (ascending UUID, FOR NO KEY UPDATE OF o) -> users (FOR NO KEY UPDATE).
	// If concurrent membership writes alter the user's organization set before users
	// is locked, roll back and retry with the refreshed membership set.
	var txErr error
	for attempt := 0; attempt < maxSetStatusLockRetries; attempt++ {
		txErr = svc.inTx(ctx, func(tx pgx.Tx) error {
			initialUser, err := user.FindByEmail(ctx, tx, email)
			if err != nil {
				return err
			}
			lockedOrgs, err := membership.LockUserOrganizations(ctx, tx, initialUser.ID)
			if err != nil {
				return err
			}
			u, err := user.FindByIDForUpdate(ctx, tx, initialUser.ID)
			if err != nil {
				return err
			}
			currentOrgs, err := membership.ListOrgRolesByUser(ctx, tx, u.ID)
			if err != nil {
				return err
			}
			if !sameLockedOrgSet(lockedOrgs, currentOrgs) {
				return errMembershipSetChanged
			}
			for _, org := range lockedOrgs {
				if org.OrganizationStatus == organization.StatusArchived || org.Role != membership.RoleOwner {
					continue
				}
				activeOwners, err := membership.CountActiveOwners(ctx, tx, org.OrganizationID)
				if err != nil {
					return err
				}
				if u.Status == user.StatusActive && activeOwners <= 1 {
					return fmt.Errorf("%w (organization %s)", membership.ErrLastOwnerProtected, org.OrganizationID)
				}
			}
			updated, err = user.UpdateStatus(ctx, tx, u.ID, user.StatusDisabled)
			if err != nil {
				return err
			}
			if err := session.RevokeAllByUser(ctx, tx, u.ID); err != nil {
				return err
			}
			return writeSecurityEvent(ctx, tx, svc.newID, &u.ID, "user.status_changed", user.OutcomeSuccess, map[string]any{
				"status": user.StatusDisabled,
			})
		})
		if !errors.Is(txErr, errMembershipSetChanged) {
			break
		}
	}
	if errors.Is(txErr, errMembershipSetChanged) {
		return errors.New("concurrent membership changes prevented disabling user; retry the command")
	}
	if txErr != nil {
		return txErr
	}
	_, err = fmt.Fprintf(stdout, "user_id: %s\nemail: %s\nstatus: %s\n", updated.ID, updated.Email, updated.Status)
	return err
}

func resolvePassword(fromStdin bool, stdin io.Reader, random io.Reader) (password string, generated string, err error) {
	if fromStdin {
		if stdin == nil {
			return "", "", errors.New("stdin reader is unavailable")
		}
		scanner := bufio.NewScanner(io.LimitReader(stdin, user.MaxPasswordLength+4))
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return "", "", fmt.Errorf("read password from stdin: %w", err)
			}
			return "", "", errors.New("no password provided on stdin")
		}
		pw := strings.TrimRight(scanner.Text(), "\r\n")
		if err := user.ValidatePassword(pw); err != nil {
			return "", "", err
		}
		return pw, "", nil
	}
	if random == nil {
		random = rand.Reader
	}
	raw := make([]byte, 18) // 24 base64url chars
	if _, err := io.ReadFull(random, raw); err != nil {
		return "", "", fmt.Errorf("generate temporary password: %w", err)
	}
	gen := base64.RawURLEncoding.EncodeToString(raw)
	return gen, gen, nil
}

func writeAuditEvent(ctx context.Context, q pgx.Tx, newID func() (string, error), orgID, action, targetType, targetID string, metadata map[string]any) error {
	aid, err := newID()
	if err != nil {
		return err
	}
	return audit.Insert(ctx, q, audit.Record{
		ID:             aid,
		OrganizationID: orgID,
		ActorType:      audit.ActorService,
		Action:         action,
		TargetType:     targetType,
		TargetID:       &targetID,
		Metadata:       metadata,
	})
}

func writeSecurityEvent(ctx context.Context, q pgx.Tx, newID func() (string, error), userID *string, eventType, outcome string, metadata map[string]any) error {
	eid, err := newID()
	if err != nil {
		return err
	}
	return user.InsertSecurityEvent(ctx, q, user.SecurityEvent{
		ID:        eid,
		UserID:    userID,
		EventType: eventType,
		Outcome:   outcome,
		Metadata:  metadata,
	})
}
