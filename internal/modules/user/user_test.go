package user

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestValidateEmail(t *testing.T) {
	got, err := ValidateEmail("  Alice.Admin@Example.COM ")
	if err != nil || got != "alice.admin@example.com" {
		t.Fatalf("ValidateEmail() = (%q, %v), want (alice.admin@example.com, nil)", got, err)
	}
	invalid := []string{
		"",
		"ab",
		"not-an-email",
		"user@localhost",
		"user@domain.",
		"Alice <alice@example.com>",
		"alice\n@example.com",
		strings.Repeat("a", 250) + "@example.com",
	}
	for _, tc := range invalid {
		if _, err := ValidateEmail(tc); !errors.Is(err, ErrInvalidEmail) {
			t.Fatalf("ValidateEmail(%q) error = %v, want ErrInvalidEmail", tc, err)
		}
	}
}

func TestValidateNameAndPassword(t *testing.T) {
	if got, err := ValidateName("  Ada Lovelace "); err != nil || got != "Ada Lovelace" {
		t.Fatalf("ValidateName() = (%q, %v)", got, err)
	}
	for _, bad := range []string{"", "   ", "bad\x00name", strings.Repeat("x", MaxNameLength+1)} {
		if _, err := ValidateName(bad); !errors.Is(err, ErrInvalidName) {
			t.Fatalf("ValidateName(%q) error = %v, want ErrInvalidName", bad, err)
		}
	}

	if err := ValidatePassword("valid-passphrase-123"); err != nil {
		t.Fatalf("ValidatePassword(valid) error = %v", err)
	}
	for _, bad := range []string{
		"short-pass",
		strings.Repeat(" ", MinPasswordLength),
		"bad\npassword123",
		strings.Repeat("a", MaxPasswordLength+1),
	} {
		if err := ValidatePassword(bad); !errors.Is(err, ErrInvalidPassword) {
			t.Fatalf("ValidatePassword(%q) error = %v, want ErrInvalidPassword", bad, err)
		}
	}
}

type captureRow struct {
	rec Record
}

func (r captureRow) Scan(dest ...any) error {
	*dest[0].(*string) = r.rec.ID
	*dest[1].(*string) = r.rec.Email
	*dest[2].(*string) = r.rec.Name
	*dest[3].(**string) = r.rec.PasswordHash
	*dest[4].(**time.Time) = r.rec.PasswordUpdatedAt
	*dest[5].(*string) = r.rec.Status
	*dest[6].(*bool) = r.rec.MFAEnabled
	*dest[7].(**time.Time) = r.rec.LastLoginAt
	*dest[8].(*time.Time) = r.rec.CreatedAt
	*dest[9].(*time.Time) = r.rec.UpdatedAt
	return nil
}

type captureQuerier struct {
	sql  string
	args []any
	rec  Record
}

func (q *captureQuerier) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	q.sql = sql
	q.args = args
	return captureRow{rec: q.rec}
}

func (q *captureQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}

func TestUserRowLockQueriesUseForNoKeyUpdate(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	want := Record{
		ID:        "019a0000-0000-7000-8000-000000000001",
		Email:     "alice@example.test",
		Name:      "Alice",
		Status:    StatusActive,
		CreatedAt: now,
		UpdatedAt: now,
	}

	qID := &captureQuerier{rec: want}
	gotID, err := FindByIDForUpdate(context.Background(), qID, want.ID)
	if err != nil {
		t.Fatalf("FindByIDForUpdate error = %v", err)
	}
	if gotID.ID != want.ID || gotID.Email != want.Email {
		t.Fatalf("FindByIDForUpdate record = %+v, want %+v", gotID, want)
	}
	if !strings.Contains(qID.sql, "FOR NO KEY UPDATE") || strings.Contains(qID.sql, "FOR UPDATE") {
		t.Fatalf("FindByIDForUpdate SQL = %q, want FOR NO KEY UPDATE (not FOR UPDATE)", qID.sql)
	}

	qEmail := &captureQuerier{rec: want}
	gotEmail, err := FindByEmailForUpdate(context.Background(), qEmail, "  Alice@Example.Test ")
	if err != nil {
		t.Fatalf("FindByEmailForUpdate error = %v", err)
	}
	if gotEmail.ID != want.ID || len(qEmail.args) != 1 || qEmail.args[0] != "alice@example.test" {
		t.Fatalf("FindByEmailForUpdate got=(%+v, args=%v)", gotEmail, qEmail.args)
	}
	if !strings.Contains(qEmail.sql, "FOR NO KEY UPDATE") || strings.Contains(qEmail.sql, "FOR UPDATE") {
		t.Fatalf("FindByEmailForUpdate SQL = %q, want FOR NO KEY UPDATE (not FOR UPDATE)", qEmail.sql)
	}
}
