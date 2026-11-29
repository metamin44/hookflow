package kek

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/metamin44/hookflow/internal/platform/secrets"
)

// FactoryConfig describes the provider-neutral inputs required to construct a
// KEK Provider. Production fails closed when no production-grade provider is
// implemented or selected.
type FactoryConfig struct {
	Mode             string
	Provider         string
	KeyringPath      string
	CurrentKID       string
	AllowedKIDs      []string
	AllowedProviders []string
}

// NewProvider constructs the configured KEK Provider through a single
// provider-neutral factory boundary. No DEK caching is performed.
func NewProvider(cfg FactoryConfig) (Provider, error) {
	if cfg.Mode != "development" && cfg.Mode != "production" {
		return nil, fmt.Errorf("%w: deployment mode must be development or production", ErrKeyring)
	}
	if cfg.Provider == "" {
		return nil, fmt.Errorf("%w: provider selector is required", ErrUnsupportedProvider)
	}
	if _, ok := ProviderTag(cfg.Provider); !ok {
		return nil, fmt.Errorf("%w: unknown provider", ErrUnsupportedProvider)
	}
	if len(cfg.AllowedProviders) > 0 && !slices.Contains(cfg.AllowedProviders, cfg.Provider) {
		return nil, fmt.Errorf("%w: provider is not allowlisted", ErrUnsupportedProvider)
	}
	if cfg.Mode == "production" && cfg.Provider == ProviderLocalFile {
		return nil, fmt.Errorf("%w: local file provider is forbidden in production", ErrUnsupportedProvider)
	}
	if !AvailableProvider(cfg.Provider) {
		return nil, fmt.Errorf("%w: provider adapter is not implemented in this build", ErrUnsupportedProvider)
	}

	switch cfg.Provider {
	case ProviderLocalFile:
		provider, err := NewFileProvider(cfg.KeyringPath, cfg.CurrentKID, FileOptions{
			AllowedKIDs: cfg.AllowedKIDs,
		})
		if err != nil {
			return nil, err
		}
		if len(cfg.AllowedKIDs) > 0 {
			if err := provider.ValidateKIDs(cfg.AllowedKIDs); err != nil {
				return nil, err
			}
		}
		return provider, nil
	default:
		return nil, fmt.Errorf("%w: provider adapter is not implemented in this build", ErrUnsupportedProvider)
	}
}

// RewrapEnvelope re-wraps a v1 secret envelope's DEK under p.CurrentKID()
// without decrypting or modifying the webhook secret ciphertext, nonce, or tag.
// It returns (encoded, changed, err). When the envelope already uses
// p.CurrentKID() and targetProvider, changed is false and no provider I/O occurs.
func RewrapEnvelope(ctx context.Context, p Provider, targetProvider byte, rawEnvelope string, orgID, endpointID [16]byte) (string, bool, error) {
	if p == nil {
		return "", false, errors.New("kek provider is required")
	}
	if err := contextDone(ctx); err != nil {
		return "", false, err
	}
	env, err := secrets.Decode(rawEnvelope)
	if err != nil {
		return "", false, err
	}
	if env.KID == p.CurrentKID() && env.Provider == targetProvider {
		return rawEnvelope, false, nil
	}

	wrappedIn := Wrapped{
		KID:      env.KID,
		Provider: env.Provider,
		Blob:     env.WrappedDEK,
	}
	kekCtx := Context{OrganizationID: orgID, EndpointID: endpointID}

	var wrappedOut Wrapped
	if rewrapper, ok := p.(Rewrapper); ok {
		wrappedOut, err = rewrapper.Rewrap(ctx, wrappedIn, kekCtx)
		if err != nil {
			return "", false, err
		}
	} else {
		dek, err := p.Unwrap(ctx, wrappedIn, kekCtx)
		if err != nil {
			return "", false, err
		}
		defer clear(dek)
		wrappedOut, err = p.Wrap(ctx, dek, kekCtx)
		if err != nil {
			return "", false, err
		}
	}

	env.KID = wrappedOut.KID
	env.Provider = wrappedOut.Provider
	env.WrappedDEK = wrappedOut.Blob
	encoded, err := env.Encode()
	if err != nil {
		return "", false, err
	}
	return encoded, true, nil
}
