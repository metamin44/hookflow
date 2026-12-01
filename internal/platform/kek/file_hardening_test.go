package kek

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/metamin44/hookflow/internal/platform/secrets"
)

func writeHardeningKeyring(t *testing.T, path, current string, keys map[string]string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"current": current, "keys": keys})
	if err != nil {
		t.Fatalf("marshal keyring: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write keyring: %v", err)
	}
}

func encodedHardeningKey(fill byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{fill}, secrets.DEKSize))
}

func TestFileProviderRejectsSymlinkKeyring(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "real-keyring.json")
	writeHardeningKeyring(t, target, "kek-1", map[string]string{
		"kek-1": encodedHardeningKey(0x31),
	})
	link := filepath.Join(dir, "symlink-keyring.json")
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable without Windows privileges: %v", err)
		}
		t.Fatalf("os.Symlink: %v", err)
	}

	_, err := NewFileProvider(link, "kek-1", FileOptions{AllowedKIDs: []string{"kek-1"}})
	if !errors.Is(err, ErrKeyring) || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("NewFileProvider(symlink) error = %v, want ErrKeyring symlink rejection", err)
	}
}

func TestFileProviderCloseZeroizesAndIsRaceSafeAndIdempotent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "keyring.json")
	writeHardeningKeyring(t, path, "kek-1", map[string]string{
		"kek-1": encodedHardeningKey(0x55),
	})
	p, err := NewFileProvider(path, "kek-1", FileOptions{AllowedKIDs: []string{"kek-1"}})
	if err != nil {
		t.Fatalf("NewFileProvider: %v", err)
	}

	// Keep a reference to the backing slice to confirm zeroization on Close.
	p.mu.RLock()
	keySlice := p.keys["kek-1"]
	p.mu.RUnlock()
	if len(keySlice) != secrets.DEKSize || bytes.Equal(keySlice, make([]byte, secrets.DEKSize)) {
		t.Fatal("loaded key slice unexpectedly empty before Close")
	}

	ctx := context.Background()
	wrapCtx := Context{OrganizationID: [16]byte{1}, EndpointID: [16]byte{2}}
	dek := bytes.Repeat([]byte{0x44}, secrets.DEKSize)
	wrapped, err := p.Wrap(ctx, dek, wrapCtx)
	if err != nil {
		t.Fatalf("Wrap before Close: %v", err)
	}

	// Race concurrent Wrap/Unwrap/ValidateKIDs against concurrent Close calls.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = p.Wrap(ctx, dek, wrapCtx)
				if out, err := p.Unwrap(ctx, wrapped, wrapCtx); err == nil {
					clear(out)
				}
				_ = p.ValidateKIDs([]string{"kek-1"})
			}
		}()
	}
	wg.Add(2)
	go func() { defer wg.Done(); _ = p.Close() }()
	go func() { defer wg.Done(); _ = p.Close() }()
	wg.Wait()

	// Idempotent third close.
	if err := p.Close(); err != nil {
		t.Fatalf("repeated Close: %v", err)
	}

	// Underlying key bytes must be zeroized.
	if !bytes.Equal(keySlice, make([]byte, secrets.DEKSize)) {
		t.Fatal("key bytes were not zeroized by Close")
	}

	// Operations after Close must fail closed.
	if _, err := p.Wrap(ctx, dek, wrapCtx); !errors.Is(err, ErrKeyring) {
		t.Fatalf("Wrap after Close = %v, want ErrKeyring", err)
	}
	if _, err := p.Unwrap(ctx, wrapped, wrapCtx); !errors.Is(err, ErrKeyring) {
		t.Fatalf("Unwrap after Close = %v, want ErrKeyring", err)
	}
	if err := p.ValidateKIDs([]string{"kek-1"}); !errors.Is(err, ErrKeyring) {
		t.Fatalf("ValidateKIDs after Close = %v, want ErrKeyring", err)
	}
}
