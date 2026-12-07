package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/user"
	"github.com/metamin44/hookflow/internal/platform/phc"
)

func TestUsageAndUnknownCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := run(context.Background(), nil, nil, &stdout, &stderr, defaultDependencies())
	if err == nil || !strings.Contains(stderr.String(), "bootstrap-owner") {
		t.Fatalf("expected usage on missing command, err=%v stderr=%q", err, stderr.String())
	}

	stderr.Reset()
	err = run(context.Background(), []string{"unknown"}, nil, &stdout, &stderr, defaultDependencies())
	if err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("expected unknown command error, got %v", err)
	}
}

func TestResolvePassword(t *testing.T) {
	pw, gen, err := resolvePassword(false, nil, strings.NewReader(strings.Repeat("r", 32)))
	if err != nil || pw == "" || pw != gen {
		t.Fatalf("generated password failed: pw=%q gen=%q err=%v", pw, gen, err)
	}
	if err := user.ValidatePassword(pw); err != nil {
		t.Fatalf("generated password failed validation: %v", err)
	}

	pw2, gen2, err := resolvePassword(true, strings.NewReader("strong-stdin-passphrase\n"), nil)
	if err != nil || pw2 != "strong-stdin-passphrase" || gen2 != "" {
		t.Fatalf("stdin password mismatch: pw=%q gen=%q err=%v", pw2, gen2, err)
	}

	if _, _, err := resolvePassword(true, strings.NewReader("too-short\n"), nil); err == nil {
		t.Fatal("expected short stdin password rejection")
	}
}

type mockCLIRow struct{ scan func(dest ...any) error }

func (r mockCLIRow) Scan(dest ...any) error { return r.scan(dest...) }

type errCLIRow struct{ err error }

func (r errCLIRow) Scan(...any) error { return r.err }

type sliceCLIRows struct {
	pgx.Rows
	data [][]any
	idx  int
}

func (r *sliceCLIRows) Close()     {}
func (r *sliceCLIRows) Err() error { return nil }
func (r *sliceCLIRows) Next() bool { return r.idx < len(r.data) }
func (r *sliceCLIRows) Scan(dest ...any) error {
	row := r.data[r.idx]
	r.idx++
	for i := range dest {
		*dest[i].(*string) = row[i].(string)
	}
	return nil
}

type fakeIdentityDB struct {
	users            map[string]user.Record
	orgs             map[string]string            // orgID -> status
	members          map[string]map[string]string // userID -> orgID -> role
	activeOwnerCount map[string]int               // orgID -> count
	revokedUsers     map[string]int

	txOps              []string
	txCommits          int
	txRollbacks        int
	injectConcurrentOn int // Injects a new membership after LockUserOrganizations on attempt N (1-based)
	attempt            int
	extraOrgID         string
	revokeErr          error
}

func (db *fakeIdentityDB) BeginTx(_ context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	db.attempt++
	return &fakeIdentityTx{db: db, attempt: db.attempt}, nil
}

type fakeIdentityTx struct {
	pgx.Tx
	db        *fakeIdentityDB
	attempt   int
	committed bool
}

func (tx *fakeIdentityTx) Commit(context.Context) error {
	tx.committed = true
	tx.db.txCommits++
	return nil
}

func (tx *fakeIdentityTx) Rollback(context.Context) error {
	if !tx.committed {
		tx.db.txRollbacks++
	}
	return nil
}

func (tx *fakeIdentityTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "FROM organization_members m") && strings.Contains(sql, "FOR NO KEY UPDATE OF o") {
		tx.db.txOps = append(tx.db.txOps, "lock_orgs")
		uid := args[0].(string)
		orgIDs := make([]string, 0, len(tx.db.members[uid]))
		for orgID := range tx.db.members[uid] {
			orgIDs = append(orgIDs, orgID)
		}
		slices.Sort(orgIDs)
		rows := make([][]any, 0, len(orgIDs))
		for _, orgID := range orgIDs {
			rows = append(rows, []any{orgID, tx.db.orgs[orgID], tx.db.members[uid][orgID]})
		}
		if tx.db.injectConcurrentOn == tx.attempt && tx.db.extraOrgID != "" {
			if tx.db.members[uid] == nil {
				tx.db.members[uid] = map[string]string{}
			}
			tx.db.members[uid][tx.db.extraOrgID] = membership.RoleOwner
		}
		return &sliceCLIRows{data: rows}, nil
	}
	if strings.Contains(sql, "FROM organization_members m") && strings.Contains(sql, "ORDER BY o.id ASC") {
		tx.db.txOps = append(tx.db.txOps, "recheck_orgs")
		uid := args[0].(string)
		orgIDs := make([]string, 0, len(tx.db.members[uid]))
		for orgID := range tx.db.members[uid] {
			orgIDs = append(orgIDs, orgID)
		}
		slices.Sort(orgIDs)
		rows := make([][]any, 0, len(orgIDs))
		for _, orgID := range orgIDs {
			rows = append(rows, []any{orgID, tx.db.orgs[orgID], tx.db.members[uid][orgID]})
		}
		return &sliceCLIRows{data: rows}, nil
	}
	return &sliceCLIRows{}, nil
}

func (tx *fakeIdentityTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	now := time.Now().UTC()
	switch {
	case strings.Contains(sql, "FROM users WHERE lower(email)") && strings.Contains(sql, "FOR NO KEY UPDATE"):
		tx.db.txOps = append(tx.db.txOps, "lock_user_email")
		email := strings.ToLower(args[0].(string))
		for _, u := range tx.db.users {
			if strings.ToLower(u.Email) == email {
				return scanFakeUser(u)
			}
		}
		return errCLIRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "SELECT status FROM organizations") && strings.Contains(sql, "FOR NO KEY UPDATE"):
		tx.db.txOps = append(tx.db.txOps, "lock_org")
		orgID := args[0].(string)
		st, ok := tx.db.orgs[orgID]
		if !ok {
			return errCLIRow{err: pgx.ErrNoRows}
		}
		return mockCLIRow{scan: func(dest ...any) error {
			*dest[0].(*string) = st
			return nil
		}}
	case strings.Contains(sql, "INSERT INTO users"):
		tx.db.txOps = append(tx.db.txOps, "insert_user")
		hash := args[3].(*string)
		u := user.Record{
			ID: args[0].(string), Email: args[1].(string), Name: args[2].(string),
			PasswordHash: hash, Status: args[4].(string), MFAEnabled: args[5].(bool),
			CreatedAt: now, UpdatedAt: now,
		}
		tx.db.users[u.ID] = u
		return scanFakeUser(u)
	case strings.Contains(sql, "UPDATE users") && strings.Contains(sql, "password_hash ="):
		tx.db.txOps = append(tx.db.txOps, "update_password")
		uid := args[0].(string)
		newHash := args[1].(string)
		u := tx.db.users[uid]
		u.PasswordHash = &newHash
		if ns, ok := args[2].(*string); ok && ns != nil {
			u.Status = *ns
		}
		u.UpdatedAt = now
		tx.db.users[uid] = u
		return scanFakeUser(u)
	case strings.Contains(sql, "FROM organization_members m") && strings.Contains(sql, "AND m.user_id ="):
		uid := args[1].(string)
		orgID := args[0].(string)
		if role, ok := tx.db.members[uid][orgID]; ok {
			u := tx.db.users[uid]
			return mockCLIRow{scan: func(dest ...any) error {
				*dest[0].(*string) = orgID
				*dest[1].(*string) = orgID
				*dest[2].(*string) = uid
				*dest[3].(*string) = u.Email
				*dest[4].(*string) = u.Name
				*dest[5].(*string) = u.Status
				*dest[6].(*string) = role
				*dest[7].(**string) = nil
				*dest[8].(*time.Time) = now
				*dest[9].(*time.Time) = now
				*dest[10].(*time.Time) = now
				return nil
			}}
		}
		return errCLIRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "INSERT INTO organization_members"):
		orgID := args[1].(string)
		uid := args[2].(string)
		role := args[3].(string)
		if tx.db.members[uid] == nil {
			tx.db.members[uid] = map[string]string{}
		}
		tx.db.members[uid][orgID] = role
		u := tx.db.users[uid]
		return mockCLIRow{scan: func(dest ...any) error {
			*dest[0].(*string) = args[0].(string)
			*dest[1].(*string) = orgID
			*dest[2].(*string) = uid
			*dest[3].(*string) = u.Email
			*dest[4].(*string) = u.Name
			*dest[5].(*string) = u.Status
			*dest[6].(*string) = role
			*dest[7].(**string) = nil
			*dest[8].(*time.Time) = now
			*dest[9].(*time.Time) = now
			*dest[10].(*time.Time) = now
			return nil
		}}
	case strings.Contains(sql, "INSERT INTO audit_logs"):
		return mockCLIRow{scan: func(dest ...any) error {
			*dest[0].(*string) = args[0].(string)
			return nil
		}}
	case strings.Contains(sql, "FROM users WHERE lower(email)") && !strings.Contains(sql, "FOR NO KEY UPDATE"):
		tx.db.txOps = append(tx.db.txOps, "select_user_unlocked")
		email := strings.ToLower(args[0].(string))
		for _, u := range tx.db.users {
			if strings.ToLower(u.Email) == email {
				return scanFakeUser(u)
			}
		}
		return errCLIRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "FROM users WHERE id =") && strings.Contains(sql, "FOR NO KEY UPDATE"):
		tx.db.txOps = append(tx.db.txOps, "lock_user")
		uid := args[0].(string)
		u, ok := tx.db.users[uid]
		if !ok {
			return errCLIRow{err: pgx.ErrNoRows}
		}
		return scanFakeUser(u)
	case strings.Contains(sql, "SELECT count(*)") && strings.Contains(sql, "role = 'owner'"):
		tx.db.txOps = append(tx.db.txOps, "count_owners")
		orgID := args[0].(string)
		return mockCLIRow{scan: func(dest ...any) error {
			*dest[0].(*int) = tx.db.activeOwnerCount[orgID]
			return nil
		}}
	case strings.Contains(sql, "UPDATE users SET status ="):
		tx.db.txOps = append(tx.db.txOps, "update_status")
		uid := args[0].(string)
		u := tx.db.users[uid]
		u.Status = args[1].(string)
		u.UpdatedAt = now
		tx.db.users[uid] = u
		return scanFakeUser(u)
	case strings.Contains(sql, "INSERT INTO user_security_events"):
		return mockCLIRow{scan: func(dest ...any) error {
			*dest[0].(*string) = args[0].(string)
			return nil
		}}
	}
	return errCLIRow{err: pgx.ErrNoRows}
}

func (tx *fakeIdentityTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "UPDATE user_sessions") && strings.Contains(sql, "revoked_at = now()") {
		tx.db.txOps = append(tx.db.txOps, "revoke_sessions")
		if tx.db.revokeErr != nil {
			return pgconn.CommandTag{}, tx.db.revokeErr
		}
		uid := args[0].(string)
		tx.db.revokedUsers[uid]++
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func scanFakeUser(u user.Record) pgx.Row {
	return mockCLIRow{scan: func(dest ...any) error {
		*dest[0].(*string) = u.ID
		*dest[1].(*string) = u.Email
		*dest[2].(*string) = u.Name
		*dest[3].(**string) = u.PasswordHash
		*dest[4].(**time.Time) = u.PasswordUpdatedAt
		*dest[5].(*string) = u.Status
		*dest[6].(*bool) = u.MFAEnabled
		*dest[7].(**time.Time) = u.LastLoginAt
		*dest[8].(*time.Time) = u.CreatedAt
		*dest[9].(*time.Time) = u.UpdatedAt
		return nil
	}}
}

func TestRunSetStatusDisabledCanonicalLockOrderAndMembershipChangeRetry(t *testing.T) {
	uid := "019a0000-0000-7000-8000-000000000001"
	org1 := "019a0000-0000-7000-8000-000000000010"
	org2 := "019a0000-0000-7000-8000-000000000020"
	seq := 0
	newID := func() (string, error) {
		seq++
		return "019a0000-0000-7000-8000-00000000090" + string(rune('0'+seq)), nil
	}

	// 1. Canonical lock order: select_user_unlocked -> lock_orgs -> lock_user -> recheck_orgs.
	t.Run("canonical_lock_order", func(t *testing.T) {
		db := &fakeIdentityDB{
			users: map[string]user.Record{
				uid: {ID: uid, Email: "owner@example.test", Name: "Owner", Status: user.StatusActive},
			},
			orgs:             map[string]string{org1: "active"},
			members:          map[string]map[string]string{uid: {org1: membership.RoleOwner}},
			activeOwnerCount: map[string]int{org1: 2},
			revokedUsers:     map[string]int{},
		}
		svc := &operatorService{db: db, random: rand.Reader, newID: newID}
		var out, errBuf bytes.Buffer
		if err := runSetStatus(context.Background(), []string{"-email", "owner@example.test", "-status", "disabled"}, &out, &errBuf, svc); err != nil {
			t.Fatalf("runSetStatus failed: %v", err)
		}
		wantPrefix := []string{"select_user_unlocked", "lock_orgs", "lock_user", "recheck_orgs", "count_owners", "update_status", "revoke_sessions"}
		if !slices.Equal(db.txOps, wantPrefix) {
			t.Fatalf("lock/query sequence = %v, want %v", db.txOps, wantPrefix)
		}
		if db.revokedUsers[uid] != 1 || db.users[uid].Status != user.StatusDisabled {
			t.Fatalf("expected user disabled and sessions revoked, got status=%s revoked=%d", db.users[uid].Status, db.revokedUsers[uid])
		}
	})

	// 2. Concurrent membership addition (AcceptInvitation / bootstrap) between lock_orgs and lock_user
	// causes clean rollback & retry locking the expanded org set, catching last-owner protection in org2.
	t.Run("concurrent_membership_change_retries_cleanly", func(t *testing.T) {
		db := &fakeIdentityDB{
			users: map[string]user.Record{
				uid: {ID: uid, Email: "owner@example.test", Name: "Owner", Status: user.StatusActive},
			},
			orgs:               map[string]string{org1: "active", org2: "active"},
			members:            map[string]map[string]string{uid: {org1: membership.RoleMember}},
			activeOwnerCount:   map[string]int{org1: 2, org2: 1}, // org2 only has this user as active owner!
			revokedUsers:       map[string]int{},
			injectConcurrentOn: 1,
			extraOrgID:         org2,
		}
		svc := &operatorService{db: db, random: rand.Reader, newID: newID}
		var out, errBuf bytes.Buffer
		err := runSetStatus(context.Background(), []string{"-email", "owner@example.test", "-status", "disabled"}, &out, &errBuf, svc)
		if !errors.Is(err, membership.ErrLastOwnerProtected) {
			t.Fatalf("runSetStatus after concurrent owner membership = %v, want ErrLastOwnerProtected", err)
		}
		if db.attempt != 2 || db.txRollbacks != 2 || db.txCommits != 0 {
			t.Fatalf("attempts=%d rollbacks=%d commits=%d, want 2 rollbacks and 0 commits", db.attempt, db.txRollbacks, db.txCommits)
		}
		if db.users[uid].Status != user.StatusActive || db.revokedUsers[uid] != 0 {
			t.Fatal("failed disable must leave user active and sessions untouched")
		}
	})
}

func TestRunBootstrapOwnerExistingUserRevokesSessionsAndAtomicity(t *testing.T) {
	orgID := "019a0000-0000-7000-8000-000000000010"
	existingUID := "019a0000-0000-7000-8000-000000000002"
	newIDFunc := func() func() (string, error) {
		n := 0
		return func() (string, error) {
			n++
			return "019a0000-0000-7000-8000-00000000080" + string(rune('0'+n)), nil
		}
	}

	// 1. Existing active user: password overwrite revokes all existing sessions in same tx.
	oldHash, err := phc.Hash("Original-Owner-Password-123!")
	if err != nil {
		t.Fatal(err)
	}
	db := &fakeIdentityDB{
		users: map[string]user.Record{
			existingUID: {
				ID: existingUID, Email: "existing@example.test", Name: "Existing", Status: user.StatusActive, PasswordHash: &oldHash,
			},
		},
		orgs:         map[string]string{orgID: "active"},
		members:      map[string]map[string]string{},
		revokedUsers: map[string]int{},
	}
	svc := &operatorService{db: db, random: rand.Reader, newID: newIDFunc()}
	var out, errBuf bytes.Buffer
	if err := runBootstrapOwner(context.Background(),
		[]string{"-organization", orgID, "-email", "existing@example.test", "-name", "Existing", "-password-stdin"},
		strings.NewReader("Overwritten-Owner-Password-456!\n"), &out, &errBuf, svc,
	); err != nil {
		t.Fatalf("bootstrap-owner existing user failed: %v", err)
	}
	if db.revokedUsers[existingUID] != 1 || db.txCommits != 1 {
		t.Fatalf("expected existing sessions revoked cleanly on password overwrite (revoked=%d commits=%d)",
			db.revokedUsers[existingUID], db.txCommits)
	}

	// 2. New owner creation does not issue unnecessary RevokeAllByUser.
	dbNew := &fakeIdentityDB{
		users:        map[string]user.Record{},
		orgs:         map[string]string{orgID: "active"},
		members:      map[string]map[string]string{},
		revokedUsers: map[string]int{},
	}
	svcNew := &operatorService{db: dbNew, random: rand.Reader, newID: newIDFunc()}
	out.Reset()
	errBuf.Reset()
	if err := runBootstrapOwner(context.Background(),
		[]string{"-organization", orgID, "-email", "fresh@example.test", "-name", "Fresh", "-password-stdin"},
		strings.NewReader("BrandNew-Owner-Password-123!\n"), &out, &errBuf, svcNew,
	); err != nil {
		t.Fatalf("bootstrap-owner new user failed: %v", err)
	}
	if slices.Contains(dbNew.txOps, "revoke_sessions") || dbNew.txCommits != 1 {
		t.Fatalf("new owner creation ops=%v commits=%d, expected no revoke_sessions", dbNew.txOps, dbNew.txCommits)
	}

	// 3. Failure in session revocation rolls back tx cleanly (password change does not commit alone).
	dbFail := &fakeIdentityDB{
		users: map[string]user.Record{
			existingUID: {
				ID: existingUID, Email: "existing@example.test", Name: "Existing", Status: user.StatusActive, PasswordHash: &oldHash,
			},
		},
		orgs:         map[string]string{orgID: "active"},
		members:      map[string]map[string]string{},
		revokedUsers: map[string]int{},
		revokeErr:    errors.New("simulated revoke failure"),
	}
	svcFail := &operatorService{db: dbFail, random: rand.Reader, newID: newIDFunc()}
	if err := runBootstrapOwner(context.Background(),
		[]string{"-organization", orgID, "-email", "existing@example.test", "-name", "Existing", "-password-stdin"},
		strings.NewReader("Should-Rollback-Password-789!\n"), &out, &errBuf, svcFail,
	); err == nil {
		t.Fatal("expected bootstrap-owner failure when session revocation fails")
	}
	if dbFail.txRollbacks != 1 || dbFail.txCommits != 0 {
		t.Fatalf("expected rollback on revoke error (rollbacks=%d commits=%d)", dbFail.txRollbacks, dbFail.txCommits)
	}
}
