package session

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
)

func TestGenerateAndValidateToken(t *testing.T) {
	raw, hash, err := Generate(strings.NewReader(strings.Repeat("k", TokenBytes)))
	if err != nil {
		t.Fatalf("Generate() error: %v", err)
	}
	if !strings.HasPrefix(raw, TokenPrefix) || len(raw) != TokenLength {
		t.Fatalf("unexpected token shape %q (len=%d)", raw, len(raw))
	}
	wantSum := sha256.Sum256([]byte(raw))
	if string(hash) != string(wantSum[:]) {
		t.Fatalf("hash mismatch")
	}

	gotHash, err := ValidateToken(raw)
	if err != nil {
		t.Fatalf("ValidateToken() error: %v", err)
	}
	if string(gotHash) != string(wantSum[:]) {
		t.Fatalf("validated hash mismatch")
	}

	invalid := []string{
		"",
		strings.TrimPrefix(raw, TokenPrefix),
		"hf_" + strings.TrimPrefix(raw, TokenPrefix),
		raw + "A",
		raw[:TokenLength-1],
		TokenPrefix + strings.Repeat("!", tokenEncLen),
	}
	for _, tc := range invalid {
		if _, err := ValidateToken(tc); !errors.Is(err, ErrInvalidToken) {
			t.Fatalf("ValidateToken(%q) error = %v, want ErrInvalidToken", tc, err)
		}
	}
}
