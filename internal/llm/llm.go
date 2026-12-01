// Package llm is the provider layer that feeds decisions to the Game Master.
//
// It defines a small Provider interface for one-shot LLM completions and ships
// two implementations plus a selector:
//
//   - a deterministic Mock provider that runs the whole game offline and in
//     tests (Req 10.1), driven by a seed and by three scripted "personalities"
//     — naive, greedy, cautious — that turn an arena.View into a move;
//   - a Bedrock provider that reads credentials from environment variables only
//     (no secrets in the repo), enforces a per-call timeout and token budget,
//     and reports ErrNoCredentials when unconfigured so the caller can fall back
//     to the mock;
//   - a Fallback wrapper and a Select constructor that implement Req 10.1:
//     use Bedrock (with mock fallback) when credentials are configured, and the
//     mock provider directly otherwise.
//
// # Dependency rules
//
// llm sits above the engine: it MAY import arena and gm (to implement gm.Policy
// and produce gm.Decision). That is acyclic because gm does not import llm. llm
// MUST NOT import web or crew. Determinism of the mock is seed-driven: it never
// reads the wall clock and never lets Go's randomized map iteration influence a
// choice.
//
// # Bedrock wiring choice
//
// The concrete AWS SDK for Go v2 Bedrock Runtime client is NOT vendored here.
// Pulling the full SDK in for a hackathon MVP adds a large, easy-to-break
// dependency tree, and the submission must build and run offline with no
// credentials (Req 10.1) and make no network calls in tests (Req 10.2). Instead
// the Bedrock provider is written against a tiny BedrockRuntime interface
// (InvokeModel) and reads credentials from the standard AWS environment
// variables. Wiring the real SDK is a one-function change (newDefaultRuntime in
// bedrock.go) that does not touch the provider logic, the timeout/budget
// enforcement, the fallback, or the selector. This keeps credentials in env
// vars only and keeps the whole game runnable offline.
package llm

import (
	"context"
	"errors"
)

// Sentinel errors the layer returns. Callers classify with errors.Is.
var (
	// ErrTimeout is returned when a completion's context deadline is exceeded
	// (or the context is already cancelled). The GM's pass-as-timeout path (Req
	// 2.5) detects this to record the turn as a pass.
	ErrTimeout = errors.New("llm: completion timed out")
	// ErrNoCredentials is returned when a provider that needs cloud credentials
	// cannot find them in the environment. Select uses it to fall back to the
	// mock provider (Req 10.1).
	ErrNoCredentials = errors.New("llm: no credentials configured")
	// ErrBudgetExceeded is returned when a request's MaxTokens exceeds the
	// provider's configured per-call token budget before any call is made.
	ErrBudgetExceeded = errors.New("llm: request exceeds token budget")
	// ErrProvider is a generic wrapper for an underlying provider failure that
	// is neither a timeout nor a missing-credentials condition.
	ErrProvider = errors.New("llm: provider error")
)

// Request is a single completion request. It carries a system prompt, the user
// prompt, and a per-call token cap. The zero value is a valid (empty) request.
type Request struct {
	// System is the system/instruction prompt (persona, playbook, rules).
	System string
	// Prompt is the user turn content (the view and the tool schema, later).
	Prompt string
	// MaxTokens caps the tokens the completion may produce. A non-positive
	// value means "provider default". Providers that enforce a token budget
	// reject a request whose MaxTokens exceeds the budget with ErrBudgetExceeded.
	MaxTokens int
	// Seed makes a deterministic provider reproducible: the same Seed and the
	// same System/Prompt yield the same Response. Ignored by providers that are
	// inherently nondeterministic (real Bedrock).
	Seed int64
}

// Response is the result of a completion.
type Response struct {
	// Text is the model's output text.
	Text string
	// TokensUsed is the number of tokens the provider reports (or estimates)
	// the call consumed. The GM charges this against an agent's budget.
	TokensUsed int
}

// Provider runs one-shot completions. Implementations must honor ctx
// cancellation and deadlines and must return ErrTimeout on a deadline exceeded.
type Provider interface {
	// Complete runs one completion. It must respect ctx: a cancelled or expired
	// context returns ErrTimeout and no partial result.
	Complete(ctx context.Context, req Request) (Response, error)
	// Name identifies the provider ("mock", "bedrock", "bedrock+mock").
	Name() string
}

// contextErr maps a context error to the package sentinel. A deadline-exceeded
// or cancelled context both surface as ErrTimeout so the GM's pass-as-timeout
// path treats them identically.
func contextErr(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return ErrTimeout
	}
	return err
}
