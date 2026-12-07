package apikey

import (
	"context"
	"errors"
	"io"

	"github.com/metamin44/hookflow/internal/platform/phc"
)

// Approved Argon2id parameters and verifier bounds (delegated to platform/phc).
const (
	ArgonVersion  = phc.ArgonVersion
	ArgonMemory   = phc.ArgonMemory
	ArgonTime     = phc.ArgonTime
	ArgonThreads  = phc.ArgonThreads
	ArgonSaltSize = phc.ArgonSaltSize
	ArgonKeySize  = phc.ArgonKeySize
	MaxPHCLength  = phc.MaxPHCLength
	MinMemory     = phc.MinMemory
	MaxMemory     = phc.MaxMemory
	MinTime       = phc.MinTime
	MaxTime       = phc.MaxTime
	MinThreads    = phc.MinThreads
	MaxThreads    = phc.MaxThreads
	MaxConcurrent = phc.MaxConcurrent
)

// Verifier errors are static and never carry token, salt or hash bytes.
var (
	// ErrMismatch reports a token that does not verify.
	ErrMismatch = errors.New("api key does not verify")
	// ErrInvalidVerifier reports a stored verifier outside the approved bounds.
	ErrInvalidVerifier = errors.New("api key verifier is invalid")
)

// Hash returns the canonical Argon2id PHC verifier for a validated token.
func Hash(token string) (string, error) {
	if _, err := ParseToken(token); err != nil {
		return "", err
	}
	return phc.Hash(token)
}

// HashWithReader is the deterministic-seam variant used by tests.
func HashWithReader(token string, reader io.Reader) (string, error) {
	if _, err := ParseToken(token); err != nil {
		return "", err
	}
	return phc.HashWithReader(token, reader)
}

// Algorithm reports the stored hash_algorithm value for new verifiers.
func Algorithm() string { return phc.Algorithm() }

// Verifier is the bounded Argon2id verification boundary for API keys. It caps
// concurrent derivations at MaxConcurrent; callers construct it once per process.
type Verifier struct {
	inner *phc.Verifier
}

// NewVerifier builds a verifier with the approved concurrency bound.
func NewVerifier() *Verifier {
	return &Verifier{inner: phc.NewVerifier()}
}

// Verify checks a token against a stored PHC verifier within the approved
// parameter bounds. Malformed tokens and verifiers fail without extra signal.
func (v *Verifier) Verify(ctx context.Context, token, encoded string) error {
	if _, err := ParseToken(token); err != nil {
		return ErrMismatch
	}
	err := v.inner.Verify(ctx, token, encoded)
	switch {
	case errors.Is(err, phc.ErrMismatch):
		return ErrMismatch
	case errors.Is(err, phc.ErrInvalidVerifier):
		return ErrInvalidVerifier
	default:
		return err
	}
}

// DummyVerify performs one full-cost derivation for an unknown prefix so that
// enumeration through response timing gains no signal.
func (v *Verifier) DummyVerify(ctx context.Context, token string) error {
	return v.inner.DummyVerify(ctx, token)
}
