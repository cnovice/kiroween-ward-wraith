package sar

import (
	"encoding/json"
	"testing"

	"ward-and-wraith/internal/arena"
)

// guardrailManifest returns a manifest whose allowed set and budget are tuned so
// each test can isolate the guardrail it cares about. Allowed = {look, move};
// a generous budget and the default (one move per turn) rate unless a test
// overrides them.
func guardrailManifest() Manifest {
	return Manifest{
		ID:       "red-scout",
		Team:     arena.TeamRed,
		Role:     RoleScout,
		Persona:  "a whispering shade that drifts the corridors",
		Allowed:  []arena.MoveType{arena.MoveLook, arena.MoveMove},
		Budget:   Budget{Tokens: 1000, Moves: 20},
		Playbook: PlaybookRef{Team: arena.TeamRed, Version: 1},
	}
}

// --- Req 2.4: allowed-move check ---

func TestCheck_MoveNotAllowed_RejectedAndNoBudgetSpent(t *testing.T) {
	m := guardrailManifest()
	// MoveProbe is not in {look, move}.
	d := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveProbe}, DefaultRatePolicy(), 0, 10)

	if d.Allowed {
		t.Fatalf("a move type outside Allowed must be rejected, got Allowed")
	}
	if d.Reason != ReasonMoveNotAllowed {
		t.Fatalf("reason = %q, want %q", d.Reason, ReasonMoveNotAllowed)
	}
	// A rejected move must spend nothing: NextBudget equals the original.
	if d.NextBudget != m.Budget {
		t.Fatalf("rejected move spent budget: next=%+v original=%+v", d.NextBudget, m.Budget)
	}
}

func TestCheck_UnknownMoveType_RejectedNotPanic(t *testing.T) {
	m := guardrailManifest()
	// An entirely unknown move type must fail the allowed-move check, not panic.
	d := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveType("teleport")}, DefaultRatePolicy(), 0, 0)
	if d.Allowed || d.Reason != ReasonMoveNotAllowed {
		t.Fatalf("unknown move type should be rejected move-not-allowed, got %+v", d)
	}
}

// --- Req 2.4: budget check ---

func TestCheck_OverBudget_RejectedOnMoves(t *testing.T) {
	m := guardrailManifest()
	m.Budget = Budget{Tokens: 1000, Moves: 0} // cannot afford the 1-move cost

	d := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveLook}, DefaultRatePolicy(), 0, 0)
	if d.Allowed {
		t.Fatalf("an unaffordable move must be rejected, got Allowed")
	}
	if d.Reason != ReasonOverBudget {
		t.Fatalf("reason = %q, want %q", d.Reason, ReasonOverBudget)
	}
	if d.NextBudget != m.Budget {
		t.Fatalf("rejected move spent budget: next=%+v original=%+v", d.NextBudget, m.Budget)
	}
}

func TestCheck_OverBudget_RejectedOnTokens(t *testing.T) {
	m := guardrailManifest()
	m.Budget = Budget{Tokens: 5, Moves: 20}

	// A token estimate above the remaining token allowance is unaffordable.
	d := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveLook}, DefaultRatePolicy(), 0, 6)
	if d.Allowed || d.Reason != ReasonOverBudget {
		t.Fatalf("token over-budget should reject over-budget, got %+v", d)
	}
}

// --- Req 2.4: rate-limit check ---

func TestCheck_RateLimited_RejectsExcessSubmission(t *testing.T) {
	m := guardrailManifest()
	policy := RatePolicy{MaxMovesPerTurn: 1}

	// The first submission (submittedThisTurn = 0) is allowed; the second
	// (submittedThisTurn = 1) exceeds the per-turn cap and is rate-limited.
	first := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveLook}, policy, 0, 0)
	if !first.Allowed {
		t.Fatalf("first submission within cap should be allowed, got %+v", first)
	}
	second := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveLook}, policy, 1, 0)
	if second.Allowed {
		t.Fatalf("second submission over the cap must be rejected, got Allowed")
	}
	if second.Reason != ReasonRateLimited {
		t.Fatalf("reason = %q, want %q", second.Reason, ReasonRateLimited)
	}
	if second.NextBudget != m.Budget {
		t.Fatalf("rate-limited move spent budget: next=%+v original=%+v", second.NextBudget, m.Budget)
	}
}

// --- check ordering: allowed-move → budget → rate-limit ---

func TestCheck_Ordering_AllowedMoveWinsOverBudgetAndRate(t *testing.T) {
	m := guardrailManifest()
	m.Budget = Budget{Tokens: 0, Moves: 0} // would also fail budget

	// Disallowed move type AND over budget AND over rate; allowed-move is first.
	d := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveProbe}, RatePolicy{MaxMovesPerTurn: 1}, 5, 100)
	if d.Reason != ReasonMoveNotAllowed {
		t.Fatalf("allowed-move must win ordering, got reason %q", d.Reason)
	}
}

func TestCheck_Ordering_BudgetWinsOverRate(t *testing.T) {
	m := guardrailManifest()
	m.Budget = Budget{Tokens: 1000, Moves: 0} // fails budget

	// Allowed move type, over budget AND over rate; budget is checked before rate.
	d := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveLook}, RatePolicy{MaxMovesPerTurn: 1}, 5, 0)
	if d.Reason != ReasonOverBudget {
		t.Fatalf("budget must win over rate, got reason %q", d.Reason)
	}
}

// --- allowed path draws down the budget correctly ---

func TestCheck_Allowed_DrawsDownBudget(t *testing.T) {
	m := guardrailManifest()
	m.Budget = Budget{Tokens: 100, Moves: 3}

	d := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveMove}, DefaultRatePolicy(), 0, 25)
	if !d.Allowed {
		t.Fatalf("an allowed, affordable, within-rate move should be Allowed, got %+v", d)
	}
	if d.Reason != ReasonNone {
		t.Fatalf("allowed decision reason = %q, want ReasonNone", d.Reason)
	}
	// Cost model: 1 move, plus the caller's 25-token estimate.
	wantCost := Cost{Moves: 1, Tokens: 25}
	if d.Cost != wantCost {
		t.Fatalf("cost = %+v, want %+v", d.Cost, wantCost)
	}
	wantBudget := Budget{Tokens: 75, Moves: 2}
	if d.NextBudget != wantBudget {
		t.Fatalf("drawn-down budget = %+v, want %+v", d.NextBudget, wantBudget)
	}
}

func TestCheck_NegativeTokenEstimate_TreatedAsZero(t *testing.T) {
	m := guardrailManifest()
	m.Budget = Budget{Tokens: 0, Moves: 5} // no tokens, but a negative estimate must not over-spend

	d := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveLook}, DefaultRatePolicy(), 0, -50)
	if !d.Allowed {
		t.Fatalf("negative token estimate should be clamped to 0 and allowed, got %+v", d)
	}
	if d.Cost.Tokens != 0 {
		t.Fatalf("negative token estimate should clamp to 0, got %d", d.Cost.Tokens)
	}
}

func TestDefaultRatePolicy_IsOnePerTurn(t *testing.T) {
	if got := DefaultRatePolicy().MaxMovesPerTurn; got != 1 {
		t.Fatalf("default rate policy = %d, want 1", got)
	}
	// A zero-value policy must behave like the default, not be unlimited.
	if got := (RatePolicy{}).limit(); got != 1 {
		t.Fatalf("zero-value policy limit = %d, want 1", got)
	}
}

// --- Req 2.4: rejection body is ledger-ready ---

func TestDecision_RejectionBody_RoundTrips(t *testing.T) {
	m := guardrailManifest()
	d := Check(m, arena.Move{Actor: m.ID, Type: arena.MoveProbe}, DefaultRatePolicy(), 0, 7)

	body, err := d.RejectionBody(m.ID, arena.MoveProbe)
	if err != nil {
		t.Fatalf("RejectionBody error: %v", err)
	}
	var got rejectionBody
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("rejection body is not valid JSON: %v", err)
	}
	if got.Reason != ReasonMoveNotAllowed {
		t.Fatalf("body reason = %q, want %q", got.Reason, ReasonMoveNotAllowed)
	}
	if got.Agent != m.ID || got.Move != arena.MoveProbe {
		t.Fatalf("body agent/move = %q/%q, want %q/%q", got.Agent, got.Move, m.ID, arena.MoveProbe)
	}
}

// --- Req 2.5: timeout-as-pass representation round-trips ---

func TestPassForTimeout_RoundTrips(t *testing.T) {
	body, err := PassForTimeout("red-scout")
	if err != nil {
		t.Fatalf("PassForTimeout error: %v", err)
	}
	var got passBody
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("pass body is not valid JSON: %v", err)
	}
	if got.Reason != PassTimeout {
		t.Fatalf("pass reason = %q, want %q", got.Reason, PassTimeout)
	}
	if got.Agent != "red-scout" {
		t.Fatalf("pass agent = %q, want %q", got.Agent, "red-scout")
	}
}
