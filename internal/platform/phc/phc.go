// Package phc provides bounded, constant-time Argon2id PHC hashing and
// verification shared across machine credentials and human passwords.
package phc

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Approved Argon2id parameters and verifier bounds.
const (
	ArgonVersion   = 19
	ArgonMemory    = 19456
	ArgonTime      = 2
	ArgonThreads   = 1
	ArgonSaltSize  = 16
	ArgonKeySize   = 32
	MaxPHCLength   = 256
	MinMemory      = 19456
	MaxMemory      = 32768
	MinTime        = 2
	MaxTime        = 4
	MinThreads     = 1
	MaxThreads     = 2
	MaxConcurrent  = 4
	hashAlgorithm  = "argon2id"
	phcPrefix      = "$argon2id$"
	verifierFields = 6
)

// Verifier errors are static and never carry secret, salt, or hash bytes.
var (
	// ErrMismatch reports a secret that does not match the stored PHC verifier.
	ErrMismatch = errors.New("secret does not verify")
	// ErrInvalidVerifier reports a stored PHC verifier outside approved bounds.
	ErrInvalidVerifier = errors.New("phc verifier is invalid")
)

// Hash returns the canonical Argon2id PHC verifier for secret.
func Hash(secret string) (string, error) {
	return HashWithReader(secret, rand.Reader)
}

// HashWithReader encodes an Argon2id PHC verifier using reader for the salt.
func HashWithReader(secret string, reader io.Reader) (string, error) {
	if secret == "" {
		return "", errors.New("phc: secret must not be empty")
	}
	if reader == nil {
		reader = rand.Reader
	}
	salt := make([]byte, ArgonSaltSize)
	if _, err := io.ReadFull(reader, salt); err != nil {
		return "", fmt.Errorf("generate phc salt: %w", err)
	}
	key := argon2.IDKey([]byte(secret), salt, ArgonTime, ArgonMemory, ArgonThreads, ArgonKeySize)
	defer clear(key)
	return fmt.Sprintf("%s$v=%d$m=%d,t=%d,p=%d$%s$%s",
		phcPrefix[:len(phcPrefix)-1], ArgonVersion, ArgonMemory, ArgonTime, ArgonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// Algorithm returns the canonical PHC algorithm identifier.
func Algorithm() string { return hashAlgorithm }

type params struct {
	memory      uint32
	time        uint32
	threads     uint8
	salt        []byte
	expectedKey []byte
}

// Verifier is the bounded Argon2id verification boundary. It limits concurrent
// derivations to MaxConcurrent to protect CPU and memory under load.
type Verifier struct {
	sem chan struct{}
}

// NewVerifier builds a verifier enforcing MaxConcurrent simultaneous derivations.
func NewVerifier() *Verifier {
	return &Verifier{sem: make(chan struct{}, MaxConcurrent)}
}

// Verify checks secret against encoded PHC verifier within approved parameter
// bounds in constant time. Malformed verifiers are rejected without derivation.
func (v *Verifier) Verify(ctx context.Context, secret, encoded string) error {
	if secret == "" {
		return ErrMismatch
	}
	parsed, err := parsePHC(encoded)
	if err != nil {
		return err
	}
	defer clear(parsed.expectedKey)
	if err := v.acquire(ctx); err != nil {
		return err
	}
	defer v.release()
	derived := argon2.IDKey([]byte(secret), parsed.salt, parsed.time, parsed.memory, parsed.threads, ArgonKeySize)
	defer clear(derived)
	if subtle.ConstantTimeCompare(derived, parsed.expectedKey) != 1 {
		return ErrMismatch
	}
	return nil
}

// DummyVerify executes one full-cost derivation against a fixed non-secret probe
// salt so unknown identifiers incur the same latency as real checks.
func (v *Verifier) DummyVerify(ctx context.Context, probe string) error {
	if err := v.acquire(ctx); err != nil {
		return err
	}
	defer v.release()
	salt := [ArgonSaltSize]byte{0x48, 0x6f, 0x6f, 0x6b, 0x46, 0x6c, 0x6f, 0x77, 0x64, 0x75, 0x6d, 0x6d, 0x79, 0x73, 0x61, 0x6c}
	derived := argon2.IDKey([]byte(probe), salt[:], ArgonTime, ArgonMemory, ArgonThreads, ArgonKeySize)
	defer clear(derived)
	return nil
}

func (v *Verifier) acquire(ctx context.Context) error {
	if ctx != nil {
		select {
		case v.sem <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	v.sem <- struct{}{}
	return nil
}

func (v *Verifier) release() { <-v.sem }

func parsePHC(encoded string) (params, error) {
	if encoded == "" || len(encoded) > MaxPHCLength {
		return params{}, ErrInvalidVerifier
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != verifierFields || parts[0] != "" || parts[1] != hashAlgorithm {
		return params{}, ErrInvalidVerifier
	}
	version, err := literalVersion(parts[2])
	if err != nil {
		return params{}, err
	}
	if version != ArgonVersion {
		return params{}, ErrInvalidVerifier
	}
	parsed, err := parseParams(parts[3])
	if err != nil {
		return params{}, err
	}
	salt, err := decodeCanonical(parts[4])
	if err != nil || len(salt) != ArgonSaltSize {
		return params{}, ErrInvalidVerifier
	}
	key, err := decodeCanonical(parts[5])
	if err != nil || len(key) != ArgonKeySize {
		return params{}, ErrInvalidVerifier
	}
	parsed.salt = salt
	parsed.expectedKey = key
	return parsed, nil
}

func literalVersion(value string) (int, error) {
	if !strings.HasPrefix(value, "v=") {
		return 0, ErrInvalidVerifier
	}
	version, err := strconv.Atoi(strings.TrimPrefix(value, "v="))
	if err != nil {
		return 0, ErrInvalidVerifier
	}
	return version, nil
}

func parseParams(value string) (params, error) {
	fields := strings.Split(value, ",")
	if len(fields) != 3 {
		return params{}, ErrInvalidVerifier
	}
	memory, err := boundedUint(fields[0], "m=", MinMemory, MaxMemory)
	if err != nil {
		return params{}, err
	}
	iterations, err := boundedUint(fields[1], "t=", MinTime, MaxTime)
	if err != nil {
		return params{}, err
	}
	threads, err := boundedUint(fields[2], "p=", MinThreads, MaxThreads)
	if err != nil {
		return params{}, err
	}
	if memory < 0 || memory > math.MaxUint32 || iterations < 0 || iterations > math.MaxUint32 ||
		threads < 0 || threads > math.MaxUint8 {
		return params{}, ErrInvalidVerifier
	}
	return params{
		memory:  uint32(memory),
		time:    uint32(iterations),
		threads: uint8(threads),
	}, nil
}

func boundedUint(field, prefix string, minimum, maximum int) (int, error) {
	if !strings.HasPrefix(field, prefix) {
		return 0, ErrInvalidVerifier
	}
	value, err := strconv.Atoi(strings.TrimPrefix(field, prefix))
	if err != nil || value < minimum || value > maximum {
		return 0, ErrInvalidVerifier
	}
	return value, nil
}

func decodeCanonical(value string) ([]byte, error) {
	decoded, err := base64.RawStdEncoding.Strict().DecodeString(value)
	if err != nil {
		return nil, ErrInvalidVerifier
	}
	if base64.RawStdEncoding.EncodeToString(decoded) != value {
		return nil, ErrInvalidVerifier
	}
	return decoded, nil
}
