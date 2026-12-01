package llm

import (
	"context"
	"fmt"
	"os"
	"time"
)

// DefaultModelID is the Bedrock model the game uses by default (a Claude model
// per steering). It is overridable via BedrockConfig.ModelID or the
// BEDROCK_MODEL_ID environment variable.
const DefaultModelID = "anthropic.claude-3-5-sonnet-20240620-v1:0"

// DefaultTimeout bounds a single Bedrock call. Every external LLM call has a
// timeout (steering); the provider derives a context deadline from it when the
// caller's context has none.
const DefaultTimeout = 30 * time.Second

// DefaultTokenBudget is the per-call token cap the Bedrock provider enforces
// when BedrockConfig.TokenBudget is unset. A request whose MaxTokens exceeds
// the budget is rejected with ErrBudgetExceeded before any call is made.
const DefaultTokenBudget = 4096

// BedrockRuntime is the minimal seam the Bedrock provider calls. It abstracts
// the AWS SDK's bedrockruntime client down to the single operation the game
// needs, so the provider logic — credential gating, timeout, token budget,
// fallback — is testable with no network and no AWS dependency. The concrete
// SDK-backed implementation is wired in newDefaultRuntime; a fake implements it
// in tests.
type BedrockRuntime interface {
	// InvokeModel runs one model invocation for modelID with a prompt and token
	// cap, honoring ctx. It returns the generated text and the tokens consumed.
	InvokeModel(ctx context.Context, modelID, system, prompt string, maxTokens int) (text string, tokensUsed int, err error)
}

// BedrockConfig configures the Bedrock provider. Credentials are never part of
// this struct: they come from the environment only (no secrets in the repo).
type BedrockConfig struct {
	// ModelID overrides DefaultModelID when non-empty.
	ModelID string
	// Timeout overrides DefaultTimeout when positive. It is the per-call
	// deadline applied when the caller's context has no earlier deadline.
	Timeout time.Duration
	// TokenBudget overrides DefaultTokenBudget when positive. A request whose
	// MaxTokens exceeds it is rejected with ErrBudgetExceeded.
	TokenBudget int
	// Runtime is the BedrockRuntime to call. When nil, NewBedrock wires the
	// default SDK-backed runtime (newDefaultRuntime). Tests inject a fake here.
	Runtime BedrockRuntime
}

// Bedrock is the Amazon Bedrock Provider. It enforces a per-call timeout and a
// per-call token budget and delegates the actual invocation to a BedrockRuntime.
// Credentials are read from the environment; absent credentials make NewBedrock
// return ErrNoCredentials so the caller can fall back to the mock (Req 10.1).
type Bedrock struct {
	modelID     string
	timeout     time.Duration
	tokenBudget int
	rt          BedrockRuntime
}

// CredentialsConfigured reports whether the standard AWS credential environment
// variables are present. It checks the two common configurations the AWS SDK's
// default chain understands:
//
//   - static keys: AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, or
//   - a shared/SSO/web-identity profile: AWS_PROFILE or
//     AWS_WEB_IDENTITY_TOKEN_FILE.
//
// A region (AWS_REGION or AWS_DEFAULT_REGION) is additionally required because
// Bedrock is a regional service. The check reads only env vars — it never opens
// a network connection and never logs any secret value.
func CredentialsConfigured() bool {
	if !hasRegion() {
		return false
	}
	if os.Getenv("AWS_ACCESS_KEY_ID") != "" && os.Getenv("AWS_SECRET_ACCESS_KEY") != "" {
		return true
	}
	if os.Getenv("AWS_PROFILE") != "" || os.Getenv("AWS_WEB_IDENTITY_TOKEN_FILE") != "" {
		return true
	}
	return false
}

// hasRegion reports whether an AWS region is configured.
func hasRegion() bool {
	return os.Getenv("AWS_REGION") != "" || os.Getenv("AWS_DEFAULT_REGION") != ""
}

// NewBedrock builds a Bedrock provider. It returns ErrNoCredentials when no
// credentials are configured in the environment (unless a Runtime is injected,
// which is how tests and custom wiring bypass the env check). When cfg.Runtime
// is nil and credentials are present, it wires the default SDK-backed runtime.
func NewBedrock(cfg BedrockConfig) (*Bedrock, error) {
	rt := cfg.Runtime
	if rt == nil {
		if !CredentialsConfigured() {
			return nil, ErrNoCredentials
		}
		var err error
		rt, err = newDefaultRuntime(cfg)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrProvider, err)
		}
	}

	modelID := cfg.ModelID
	if modelID == "" {
		if env := os.Getenv("BEDROCK_MODEL_ID"); env != "" {
			modelID = env
		} else {
			modelID = DefaultModelID
		}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	budget := cfg.TokenBudget
	if budget <= 0 {
		budget = DefaultTokenBudget
	}

	return &Bedrock{modelID: modelID, timeout: timeout, tokenBudget: budget, rt: rt}, nil
}

// Name identifies the provider.
func (*Bedrock) Name() string { return "bedrock" }

// Complete runs one Bedrock completion under a per-call timeout and token
// budget. It rejects an over-budget request before any call, derives a deadline
// from the configured timeout when the caller supplied none, and maps a
// deadline-exceeded or cancelled context to ErrTimeout so the GM's
// pass-as-timeout path (Req 2.5) and the Fallback wrapper can act on it.
func (b *Bedrock) Complete(ctx context.Context, req Request) (Response, error) {
	// Token budget enforced before spending anything.
	if req.MaxTokens > b.tokenBudget {
		return Response{}, fmt.Errorf("%w: requested %d > budget %d", ErrBudgetExceeded, req.MaxTokens, b.tokenBudget)
	}

	// Honor an already-cancelled context immediately.
	if err := ctx.Err(); err != nil {
		return Response{}, contextErr(err)
	}

	// Apply the per-call timeout only when the caller's context has no earlier
	// deadline, so an explicit caller deadline always wins.
	callCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		callCtx, cancel = context.WithTimeout(ctx, b.timeout)
		defer cancel()
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 || maxTokens > b.tokenBudget {
		maxTokens = b.tokenBudget
	}

	text, used, err := b.rt.InvokeModel(callCtx, b.modelID, req.System, req.Prompt, maxTokens)
	if err != nil {
		if contextErr(callCtx.Err()) == ErrTimeout {
			return Response{}, ErrTimeout
		}
		if contextErr(err) == ErrTimeout {
			return Response{}, ErrTimeout
		}
		return Response{}, fmt.Errorf("%w: %v", ErrProvider, err)
	}
	if used > b.tokenBudget {
		used = b.tokenBudget
	}
	return Response{Text: text, TokensUsed: used}, nil
}

// newDefaultRuntime is the single seam where the real AWS SDK for Go v2 Bedrock
// Runtime client would be wired. It is intentionally left unimplemented for the
// offline MVP: the submission must build and run with no credentials and make
// no network calls in tests (Req 10.1, 10.2), and pulling the full SDK in now
// adds a large, flaky dependency tree. Wiring it later means loading the SDK's
// default config (which reads credentials from the AWS environment chain) and
// returning an adapter that implements BedrockRuntime over bedrockruntime's
// InvokeModel/Converse API. No other code in this package changes.
func newDefaultRuntime(cfg BedrockConfig) (BedrockRuntime, error) {
	return nil, fmt.Errorf("bedrock SDK runtime not wired in this build; inject BedrockConfig.Runtime")
}
