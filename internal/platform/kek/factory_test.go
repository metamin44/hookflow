package kek

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/metamin44/hookflow/internal/platform/secrets"
)

func writeTestKeyring(t *testing.T, current string, keys map[string][]byte) string {
	t.Helper()
	encoded := make(map[string]string, len(keys))
	for kid, key := range keys {
		encoded[kid] = base64.RawURLEncoding.EncodeToString(key)
	}
	raw, err := json.Marshal(map[string]any{"current": current, "keys": encoded})
	if err != nil {
		t.Fatalf("marshal keyring: %v", err)
	}
	path := filepath.Join(t.TempDir(), "keyring.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write keyring: %v", err)
	}
	return path
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return b
}

type nonRewrapperProvider struct{ inner Provider }

func (p nonRewrapperProvider) Wrap(ctx context.Context, dek []byte, c Context) (Wrapped, error) {
	return p.inner.Wrap(ctx, dek, c)
}
func (p nonRewrapperProvider) Unwrap(ctx context.Context, w Wrapped, c Context) ([]byte, error) {
	return p.inner.Unwrap(ctx, w, c)
}
func (p nonRewrapperProvider) CurrentKID() string { return p.inner.CurrentKID() }

func TestNewProviderFactoryBoundaries(t *testing.T) {
	k1 := randomBytes(t, secrets.DEKSize)
	ringPath := writeTestKeyring(t, "kek-1", map[string][]byte{"kek-1": k1})

	// Production + file must fail closed.
	if _, err := NewProvider(FactoryConfig{
		Mode:             "production",
		Provider:         ProviderLocalFile,
		KeyringPath:      ringPath,
		CurrentKID:       "kek-1",
		AllowedKIDs:      []string{"kek-1"},
		AllowedProviders: []string{ProviderLocalFile},
	}); !errors.Is(err, ErrUnsupportedProvider) {
		t.Fatalf("production+file err = %v, want ErrUnsupportedProvider", err)
	}

	// Unimplemented cloud adapters must fail closed.
	for _, name := range []string{ProviderAWSKMS, ProviderGCPKMS, ProviderVault} {
		if _, err := NewProvider(FactoryConfig{
			Mode:             "production",
			Provider:         name,
			CurrentKID:       "kek-1",
			AllowedKIDs:      []string{"kek-1"},
			AllowedProviders: []string{name},
		}); !errors.Is(err, ErrUnsupportedProvider) {
			t.Fatalf("provider %s err = %v, want ErrUnsupportedProvider", name, err)
		}
	}

	// Development + file succeeds and validates allowlist.
	p, err := NewProvider(FactoryConfig{
		Mode:             "development",
		Provider:         ProviderLocalFile,
		KeyringPath:      ringPath,
		CurrentKID:       "kek-1",
		AllowedKIDs:      []string{"kek-1"},
		AllowedProviders: []string{ProviderLocalFile},
	})
	if err != nil {
		t.Fatalf("development+file err = %v", err)
	}
	if p.CurrentKID() != "kek-1" {
		t.Fatalf("CurrentKID() = %q, want kek-1", p.CurrentKID())
	}
}

func TestRewrapEnvelopeFastPathFallbackAndZeroLeak(t *testing.T) {
	k1 := randomBytes(t, secrets.DEKSize)
	k2 := randomBytes(t, secrets.DEKSize)
	ring1Path := writeTestKeyring(t, "kek-1", map[string][]byte{"kek-1": k1})
	ring2Path := writeTestKeyring(t, "kek-2", map[string][]byte{"kek-1": k1, "kek-2": k2})

	p1, err := NewFileProvider(ring1Path, "kek-1", FileOptions{AllowedKIDs: []string{"kek-1"}})
	if err != nil {
		t.Fatalf("p1: %v", err)
	}
	p2, err := NewFileProvider(ring2Path, "kek-2", FileOptions{AllowedKIDs: []string{"kek-1", "kek-2"}})
	if err != nil {
		t.Fatalf("p2: %v", err)
	}

	orgID := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	epID := [16]byte{16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1}
	plaintext := []byte("super-secret-webhook-signing-key-value")

	dek, err := secrets.NewDEK(secrets.DefaultReader())
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := secrets.NewNonce(secrets.DefaultReader())
	if err != nil {
		t.Fatal(err)
	}
	aad, err := secrets.BuildAAD(secrets.AlgorithmAES256GCM, secrets.PurposeWebhookSecret, nonce, secrets.UUID(orgID), secrets.UUID(epID))
	if err != nil {
		t.Fatal(err)
	}
	ct, tag, err := secrets.Seal(dek, nonce, plaintext, aad[:])
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := p1.Wrap(context.Background(), dek, Context{OrganizationID: orgID, EndpointID: epID})
	if err != nil {
		t.Fatal(err)
	}
	rawV1, err := (secrets.Envelope{
		Version:    secrets.EnvelopeVersion,
		Algorithm:  secrets.AlgorithmAES256GCM,
		Purpose:    secrets.PurposeWebhookSecret,
		KID:        wrapped.KID,
		Provider:   wrapped.Provider,
		WrappedDEK: wrapped.Blob,
		Nonce:      nonce,
		Ciphertext: ct,
		Tag:        tag,
	}).Encode()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		prov Provider
	}{
		{"rewrapper_fast_path", p2},
		{"unwrap_wrap_fallback", nonRewrapperProvider{inner: p2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rewrapped, changed, err := RewrapEnvelope(context.Background(), tc.prov, secrets.ProviderLocalFile, rawV1, orgID, epID)
			if err != nil || !changed {
				t.Fatalf("RewrapEnvelope = (changed=%t, err=%v)", changed, err)
			}
			env, err := secrets.Decode(rewrapped)
			if err != nil {
				t.Fatalf("Decode rewrapped: %v", err)
			}
			if env.KID != "kek-2" {
				t.Fatalf("rewrapped KID = %q, want kek-2", env.KID)
			}
			// Idempotent second call performs no change.
			again, changedAgain, err := RewrapEnvelope(context.Background(), tc.prov, secrets.ProviderLocalFile, rewrapped, orgID, epID)
			if err != nil || changedAgain || again != rewrapped {
				t.Fatalf("idempotent rewrap = (changed=%t, err=%v)", changedAgain, err)
			}
			// Unwrap with p2 and decrypt must yield exact original plaintext.
			gotDEK, err := p2.Unwrap(context.Background(), Wrapped{KID: env.KID, Provider: env.Provider, Blob: env.WrappedDEK}, Context{OrganizationID: orgID, EndpointID: epID})
			if err != nil {
				t.Fatalf("Unwrap rewrapped: %v", err)
			}
			gotPlain, err := secrets.Open(gotDEK, env.Nonce, env.Ciphertext, env.Tag, aad[:])
			if err != nil || !bytes.Equal(gotPlain, plaintext) {
				t.Fatalf("Open rewrapped failed: err=%v match=%t", err, bytes.Equal(gotPlain, plaintext))
			}
		})
	}

	// Wrong tenant context fails closed without leaking plaintext or envelope bytes.
	wrongOrg := orgID
	wrongOrg[0] ^= 0xff
	_, _, err = RewrapEnvelope(context.Background(), p2, secrets.ProviderLocalFile, rawV1, wrongOrg, epID)
	if !errors.Is(err, ErrAuthentication) {
		t.Fatalf("wrong tenant context err = %v, want ErrAuthentication", err)
	}
	if strings.Contains(err.Error(), string(plaintext)) || strings.Contains(err.Error(), rawV1) {
		t.Fatalf("error leaked secret material: %v", err)
	}

	// Missing KID fails closed with ErrUnknownKID.
	ringOnlyK2 := writeTestKeyring(t, "kek-2", map[string][]byte{"kek-2": k2})
	pOnly2, err := NewFileProvider(ringOnlyK2, "kek-2", FileOptions{AllowedKIDs: []string{"kek-2"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := RewrapEnvelope(context.Background(), pOnly2, secrets.ProviderLocalFile, rawV1, orgID, epID); !errors.Is(err, ErrUnknownKID) {
		t.Fatalf("missing kid err = %v, want ErrUnknownKID", err)
	}
}
