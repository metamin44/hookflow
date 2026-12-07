package phc

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestHashAndVerifyRoundTrip(t *testing.T) {
	secret := "correct-horse-battery-staple"
	encoded, err := HashWithReader(secret, strings.NewReader(strings.Repeat("s", ArgonSaltSize)))
	if err != nil {
		t.Fatalf("HashWithReader() error: %v", err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("unexpected PHC prefix: %q", encoded)
	}
	if len(encoded) > MaxPHCLength {
		t.Fatalf("PHC length = %d, want <= %d", len(encoded), MaxPHCLength)
	}
	v := NewVerifier()
	if err := v.Verify(context.Background(), secret, encoded); err != nil {
		t.Fatalf("Verify() error: %v", err)
	}
	if err := v.Verify(context.Background(), "wrong-secret-value", encoded); !errors.Is(err, ErrMismatch) {
		t.Fatalf("Verify(wrong) error = %v, want ErrMismatch", err)
	}
	if err := v.Verify(context.Background(), "", encoded); !errors.Is(err, ErrMismatch) {
		t.Fatalf("Verify(empty) error = %v, want ErrMismatch", err)
	}
}

func TestVerifyRejectsMalformedPHC(t *testing.T) {
	salt := base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat("s", ArgonSaltSize)))
	key := base64.RawStdEncoding.EncodeToString(make([]byte, ArgonKeySize))
	cases := map[string]string{
		"empty":           "",
		"too_long":        strings.Repeat("$", MaxPHCLength+1),
		"wrong_alg":       "$argon2i$v=19$m=19456,t=2,p=1$" + salt + "$" + key,
		"wrong_version":   "$argon2id$v=18$m=19456,t=2,p=1$" + salt + "$" + key,
		"memory_low":      "$argon2id$v=19$m=19455,t=2,p=1$" + salt + "$" + key,
		"memory_high":     "$argon2id$v=19$m=32769,t=2,p=1$" + salt + "$" + key,
		"time_low":        "$argon2id$v=19$m=19456,t=1,p=1$" + salt + "$" + key,
		"time_high":       "$argon2id$v=19$m=19456,t=5,p=1$" + salt + "$" + key,
		"threads_zero":    "$argon2id$v=19$m=19456,t=2,p=0$" + salt + "$" + key,
		"threads_high":    "$argon2id$v=19$m=19456,t=2,p=3$" + salt + "$" + key,
		"short_salt":      "$argon2id$v=19$m=19456,t=2,p=1$" + salt[:20] + "$" + key,
		"short_key":       "$argon2id$v=19$m=19456,t=2,p=1$" + salt + "$" + key[:40],
		"padded":          "$argon2id$v=19$m=19456,t=2,p=1$" + salt + "=$" + key,
		"missing_field":   "$argon2id$v=19$m=19456,t=2$" + salt + "$" + key,
		"reordered_param": "$argon2id$v=19$t=2,m=19456,p=1$" + salt + "$" + key,
	}
	v := NewVerifier()
	for name, encoded := range cases {
		t.Run(name, func(t *testing.T) {
			if err := v.Verify(context.Background(), "some-secret", encoded); !errors.Is(err, ErrInvalidVerifier) {
				t.Fatalf("Verify() = %v, want ErrInvalidVerifier", err)
			}
		})
	}
}

func TestDummyVerifyAndConcurrencyBound(t *testing.T) {
	v := NewVerifier()
	if err := v.DummyVerify(context.Background(), "probe-input"); err != nil {
		t.Fatalf("DummyVerify() error: %v", err)
	}
	for i := 0; i < MaxConcurrent; i++ {
		v.sem <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := v.DummyVerify(ctx, "probe-input"); !errors.Is(err, context.Canceled) {
		t.Fatalf("DummyVerify(canceled) = %v, want context.Canceled", err)
	}
	for i := 0; i < MaxConcurrent; i++ {
		<-v.sem
	}
}
