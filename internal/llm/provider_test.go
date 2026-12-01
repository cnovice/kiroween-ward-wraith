package llm_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"

	"ward-and-wraith/internal/llm"
)

// TestMockDeterministic asserts the mock provider is a pure function of its
// inputs: the same seed and the same System/Prompt produce the identical
// Response (Req 10.1 — the mock is what makes the game reproducible offline).
func TestMockDeterministic(t *testing.T) {
	m := llm.NewMock()
	req := llm.Request{System: "you are a wraith", Prompt: "look around", Seed: 7}

	a, err := m.Complete(context.Background(), req)
	if err != nil {
		t.Fatalf("complete a: %v", err)
	}
	b, err := m.Complete(context.Background(), req)
	if err != nil {
		t.Fatalf("complete b: %v", err)
	}
	if a != b {
		t.Fatalf("mock not deterministic: %+v != %+v", a, b)
	}
	if a.Text == "" {
		t.Fatal("mock produced empty text")
	}
}

// TestMockDistinctInputsDistinctOutput shows different inputs yield different
// (but still reproducible) output, so the mock is a usable stand-in rather than
// a constant.
func TestMockDistinctInputsDistinctOutput(t *testing.T) {
	m := llm.NewMock()
	a, _ := m.Complete(context.Background(), llm.Request{Prompt: "one", Seed: 1})
	b, _ := m.Complete(context.Background(), llm.Request{Prompt: "two", Seed: 1})
	c, _ := m.Complete(context.Background(), llm.Request{Prompt: "one", Seed: 2})
	if a.Text == b.Text {
		t.Fatal("different prompts produced identical text")
	}
	if a.Text == c.Text {
		t.Fatal("different seeds produced identical text")
	}
}

// TestMockDeterminismProperty is the property-based form of determinism: for any
// seed and any pair of prompts, two completions of the same request agree and
// never exceed the request's token cap.
//
// Validates: Requirements 10.1
func TestMockDeterminismProperty(t *testing.T) {
	m := llm.NewMock()
	rapid.Check(t, func(rt *rapid.T) {
		seed := rapid.Int64().Draw(rt, "seed")
		system := rapid.String().Draw(rt, "system")
		prompt := rapid.String().Draw(rt, "prompt")
		maxTok := rapid.IntRange(0, 1000).Draw(rt, "maxTokens")
		req := llm.Request{System: system, Prompt: prompt, Seed: seed, MaxTokens: maxTok}

		r1, err1 := m.Complete(context.Background(), req)
		r2, err2 := m.Complete(context.Background(), req)
		if err1 != nil || err2 != nil {
			rt.Fatalf("unexpected error: %v / %v", err1, err2)
		}
		if r1 != r2 {
			rt.Fatalf("non-deterministic for req %+v: %+v != %+v", req, r1, r2)
		}
		if maxTok > 0 && r1.TokensUsed > maxTok {
			rt.Fatalf("TokensUsed %d exceeds MaxTokens %d", r1.TokensUsed, maxTok)
		}
	})
}

// TestMockTimeoutOnCancelledContext asserts the mock honors context: an
// already-cancelled context returns ErrTimeout without producing a result. This
// is how tests exercise the GM's pass-as-timeout path (Req 2.5) with no sleep.
func TestMockTimeoutOnCancelledContext(t *testing.T) {
	m := llm.NewMock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // expire immediately

	_, err := m.Complete(ctx, llm.Request{Prompt: "hi"})
	if !errors.Is(err, llm.ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
}

// TestBedrockNoCredentials asserts that, with no AWS env vars and no injected
// runtime, NewBedrock reports ErrNoCredentials so the caller can fall back to
// the mock (Req 10.1). No network is touched.
func TestBedrockNoCredentials(t *testing.T) {
	clearAWSEnv(t)

	_, err := llm.NewBedrock(llm.BedrockConfig{})
	if !errors.Is(err, llm.ErrNoCredentials) {
		t.Fatalf("err = %v, want ErrNoCredentials", err)
	}
}

// TestSelectFallsBackToMockWithoutCredentials asserts Req 10.1 at the selector
// level: with no credentials configured, Select returns the mock provider.
func TestSelectFallsBackToMockWithoutCredentials(t *testing.T) {
	clearAWSEnv(t)

	p := llm.Select(llm.Config{})
	if p.Name() != "mock" {
		t.Fatalf("provider = %q, want mock", p.Name())
	}
	// And it works offline.
	if _, err := p.Complete(context.Background(), llm.Request{Prompt: "x"}); err != nil {
		t.Fatalf("mock complete: %v", err)
	}
}

// TestSelectForceMock asserts ForceMock yields the mock even if a runtime is
// present (demo mode / CI).
func TestSelectForceMock(t *testing.T) {
	p := llm.Select(llm.Config{ForceMock: true, Bedrock: llm.BedrockConfig{Runtime: okRuntime{}}})
	if p.Name() != "mock" {
		t.Fatalf("provider = %q, want mock", p.Name())
	}
}

// TestSelectUsesBedrockWithFallbackWhenConfigured asserts that an injected
// runtime (standing in for configured credentials) produces a Bedrock provider
// wrapped in a mock fallback.
func TestSelectUsesBedrockWithFallbackWhenConfigured(t *testing.T) {
	p := llm.Select(llm.Config{Bedrock: llm.BedrockConfig{Runtime: okRuntime{}}})
	if p.Name() != "bedrock+mock" {
		t.Fatalf("provider = %q, want bedrock+mock", p.Name())
	}
	resp, err := p.Complete(context.Background(), llm.Request{Prompt: "hello"})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if resp.Text != "ok:hello" {
		t.Fatalf("text = %q, want ok:hello", resp.Text)
	}
}

// TestBedrockTimeout asserts the timeout path: a call whose context deadline is
// already exceeded returns ErrTimeout, with no real network wait. The runtime
// also reports the context error, matching real SDK behaviour.
func TestBedrockTimeout(t *testing.T) {
	b, err := llm.NewBedrock(llm.BedrockConfig{Runtime: ctxErrRuntime{}})
	if err != nil {
		t.Fatalf("new bedrock: %v", err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	_, err = b.Complete(ctx, llm.Request{Prompt: "slow"})
	if !errors.Is(err, llm.ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
}

// TestBedrockBudgetExceeded asserts the token-budget check rejects an
// over-budget request before any call is made.
func TestBedrockBudgetExceeded(t *testing.T) {
	b, err := llm.NewBedrock(llm.BedrockConfig{Runtime: okRuntime{}, TokenBudget: 100})
	if err != nil {
		t.Fatalf("new bedrock: %v", err)
	}
	_, err = b.Complete(context.Background(), llm.Request{Prompt: "x", MaxTokens: 101})
	if !errors.Is(err, llm.ErrBudgetExceeded) {
		t.Fatalf("err = %v, want ErrBudgetExceeded", err)
	}
}

// TestFallbackOnTimeout asserts the Fallback wrapper degrades to the secondary
// provider when the primary times out — the steering "fallback to the mock"
// rule.
func TestFallbackOnTimeout(t *testing.T) {
	primary, err := llm.NewBedrock(llm.BedrockConfig{Runtime: errRuntime{err: llm.ErrTimeout}})
	if err != nil {
		t.Fatalf("new bedrock: %v", err)
	}
	fb := llm.NewFallback(primary, llm.NewMock())

	resp, err := fb.Complete(context.Background(), llm.Request{Prompt: "x", Seed: 1})
	if err != nil {
		t.Fatalf("fallback complete: %v", err)
	}
	if resp.Text == "" {
		t.Fatal("fallback produced no text")
	}
}

// --- test doubles for BedrockRuntime (no network) ---

// okRuntime returns a deterministic "ok:<prompt>" with a small token count.
type okRuntime struct{}

func (okRuntime) InvokeModel(_ context.Context, _, _, prompt string, _ int) (string, int, error) {
	return "ok:" + prompt, 10, nil
}

// ctxErrRuntime reports the context's own error, as a real SDK call would when
// the deadline is exceeded.
type ctxErrRuntime struct{}

func (ctxErrRuntime) InvokeModel(ctx context.Context, _, _, _ string, _ int) (string, int, error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	return "", 0, context.DeadlineExceeded
}

// errRuntime always fails with a fixed error, to drive the fallback path.
type errRuntime struct{ err error }

func (r errRuntime) InvokeModel(context.Context, string, string, string, int) (string, int, error) {
	return "", 0, r.err
}

// clearAWSEnv unsets the AWS credential environment variables for the duration
// of a test so credential detection is deterministic regardless of the host.
func clearAWSEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"AWS_REGION", "AWS_DEFAULT_REGION",
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY",
		"AWS_PROFILE", "AWS_WEB_IDENTITY_TOKEN_FILE",
	} {
		t.Setenv(k, "")
	}
}
