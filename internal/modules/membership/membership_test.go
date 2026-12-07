package membership

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
)

func TestValidRoleAndInvitationTokens(t *testing.T) {
	for _, r := range []string{RoleOwner, RoleAdmin, RoleMember, RoleViewer} {
		if !ValidRole(r) {
			t.Fatalf("ValidRole(%q) = false, want true", r)
		}
	}
	for _, r := range []string{"", "developer", "OWNER", "superadmin"} {
		if ValidRole(r) {
			t.Fatalf("ValidRole(%q) = true, want false", r)
		}
	}

	raw, hash, err := GenerateInvitationToken(strings.NewReader(strings.Repeat("i", InvitationTokenBytes)))
	if err != nil {
		t.Fatalf("GenerateInvitationToken() error: %v", err)
	}
	if !strings.HasPrefix(raw, InvitationTokenPrefix) || len(raw) != InvitationTokenLength {
		t.Fatalf("unexpected invitation token %q", raw)
	}
	wantSum := sha256.Sum256([]byte(raw))
	if string(hash) != string(wantSum[:]) {
		t.Fatal("hash mismatch")
	}
	got, err := ValidateInvitationToken(raw)
	if err != nil || string(got) != string(wantSum[:]) {
		t.Fatalf("ValidateInvitationToken() = (%x, %v)", got, err)
	}
	for _, bad := range []string{"", "hfsess_" + strings.Repeat("A", invEncLen), raw + "x"} {
		if _, err := ValidateInvitationToken(bad); !errors.Is(err, ErrInvalidInvitationToken) {
			t.Fatalf("ValidateInvitationToken(%q) = %v, want ErrInvalidInvitationToken", bad, err)
		}
	}
}
