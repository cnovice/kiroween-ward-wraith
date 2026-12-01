package llm

import (
	"context"
	"errors"
)

// Fallback is a Provider that tries a primary provider and, on a timeout, a
// provider error, or a missing-credentials condition, falls back to a secondary
// provider. It implements the steering rule that every external LLM call falls
// back to the mock provider.
//
// It does not fall back on an over-budget request (ErrBudgetExceeded): that is a
// caller mistake, not a provider outage, so the error surfaces unchanged.
type Fallback struct {
	primary   Provider
	secondary Provider
}

// NewFallback wraps a primary provider with a secondary fallback. Both must be
// non-nil.
func NewFallback(primary, secondary Provider) *Fallback {
	return &Fallback{primary: primary, secondary: secondary}
}

// Name identifies the composed provider, e.g. "bedrock+mock".
func (f *Fallback) Name() string {
	return f.primary.Name() + "+" + f.secondary.Name()
}

// Complete tries the primary provider first. On ErrTimeout, ErrProvider or
// ErrNoCredentials it retries on the secondary with the same request and
// context. A successful primary call, or an ErrBudgetExceeded, is returned as
// is without consulting the secondary.
func (f *Fallback) Complete(ctx context.Context, req Request) (Response, error) {
	resp, err := f.primary.Complete(ctx, req)
	if err == nil {
		return resp, nil
	}
	if errors.Is(err, ErrBudgetExceeded) {
		return Response{}, err
	}
	// Any outage-style error (timeout, provider failure, missing credentials,
	// or an unexpected error) degrades to the secondary, which must never fail
	// on a live context. This keeps the game running offline.
	return f.secondary.Complete(ctx, req)
}

// Config selects and configures the provider for a run.
type Config struct {
	// Bedrock configures the Bedrock provider used when credentials are present.
	Bedrock BedrockConfig
	// ForceMock forces the mock provider regardless of credentials. Useful for
	// demo mode and CI even on a machine that happens to have AWS creds set.
	ForceMock bool
}

// Select implements Req 10.1: WHERE no LLM credentials are configured THE SYSTEM
// SHALL run all agents on the mock provider.
//
//   - With ForceMock set, or with no credentials configured, it returns the
//     deterministic mock provider directly.
//   - With credentials configured, it returns Bedrock wrapped in a Fallback to
//     the mock, so a timeout, provider error, or late credential failure still
//     degrades gracefully to offline operation (the steering fallback rule).
//
// If Bedrock construction fails despite credentials appearing present (e.g. the
// SDK runtime is not wired in this build), Select degrades to the mock provider
// rather than returning an unusable provider — the game must always run.
func Select(cfg Config) Provider {
	mock := NewMock()
	if cfg.ForceMock || !hasBedrockCredentials(cfg.Bedrock) {
		return mock
	}
	bedrock, err := NewBedrock(cfg.Bedrock)
	if err != nil {
		// Credentials looked present but the provider could not be built; run
		// offline on the mock (Req 10.1 spirit: the game always runs).
		return mock
	}
	return NewFallback(bedrock, mock)
}

// hasBedrockCredentials reports whether Bedrock can be attempted: either a
// Runtime was injected (tests/custom wiring) or the environment supplies
// credentials.
func hasBedrockCredentials(cfg BedrockConfig) bool {
	return cfg.Runtime != nil || CredentialsConfigured()
}
