package retention

import (
	"testing"
	"time"
)

func TestDefaultPolicyIncludesIdentityRetention(t *testing.T) {
	p := DefaultPolicy()
	if err := p.Validate(); err != nil {
		t.Fatalf("DefaultPolicy().Validate() error = %v", err)
	}
	if p.SessionsRetention != 30*24*time.Hour {
		t.Fatalf("SessionsRetention = %s, want 720h", p.SessionsRetention)
	}
	if p.InvitationsRetention != 30*24*time.Hour {
		t.Fatalf("InvitationsRetention = %s, want 720h", p.InvitationsRetention)
	}

	badSess := p
	badSess.SessionsRetention = 0
	if err := badSess.Validate(); err == nil {
		t.Fatal("expected error for zero SessionsRetention")
	}

	badInv := p
	badInv.InvitationsRetention = -time.Minute
	if err := badInv.Validate(); err == nil {
		t.Fatal("expected error for negative InvitationsRetention")
	}
}
