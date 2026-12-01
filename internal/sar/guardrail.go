// Guardrails for agent moves (Req 2.4, 2.5).
//
// Before the Game Master hands a proposed move to the Arena it must pass three
// checks, in this fixed order (design.md, "sar" section):
//
//	allowed-move check → budget check → rate-limit check
//
// The checks live here, in sar, because sar already owns the Manifest and the
// Budget accounting. They are deliberately pure: Check takes the agent's
// manifest, the move, a per-turn rate policy, the already-used turn count and
// an optional token estimate, and returns a structured Decision. It mutates
// nothing — not the registry, not the Arena, not the ledger. This keeps the
// engine dependency direction clean (sar imports only arena) and keeps the
// decision deterministic: there is no wall clock and no map iteration here.
//
// The seam with the GM (task 6):
//
//   - On an Allowed decision the Decision carries the drawn-down Budget
//     (Decision.NextBudget). The GM persists that as the agent's new budget and
//     lets the move proceed to arena.Apply.
//   - On a Rejected decision the Decision carries a machine-stable Reason code
//     (one of the Reason* constants) suitable for a ledger KindRejected body.
//     The GM appends the KindRejected event itself; sar never imports ledger.
//     RejectionBody is a ready-made, JSON-serialisable body for that event.
//   - Req 2.5 (an LLM call that exceeds its timeout counts as a pass) is a
//     different path: the GM never calls Check for a timed-out turn because
//     there is no move to check. Instead it records the turn as a pass with an
//     agent fault. PassForTimeout builds the ledger body for that case
//     (KindAgentFault). The real timeout mechanism belongs to the llm layer
//     (task 7); only the representation lives here.
package sar

import (
	"encoding/json"

	"ward-and-wraith/internal/arena"
)

// Reason codes for a guardrail rejection. They are machine-stable so the GM and
// tests can match on them and so they can be embedded directly in a ledger
// KindRejected body. The empty-string zero value is intentionally not a valid
// reason; an Allowed decision carries ReasonNone.
const (
	// ReasonNone is the reason on an Allowed decision (no rejection).
	ReasonNone = ""
	// ReasonMoveNotAllowed means the move's Type is absent from the agent's
	// Manifest.Allowed set.
	ReasonMoveNotAllowed = "move-not-allowed"
	// ReasonOverBudget means the agent cannot afford the move's estimated cost
	// against its remaining Budget.
	ReasonOverBudget = "over-budget"
	// ReasonRateLimited means the agent has already submitted the maximum number
	// of moves the rate policy permits this turn.
	ReasonRateLimited = "rate-limited"
)

// PassReason classifies why a turn was recorded as a pass rather than a move.
// Req 2.5 needs exactly one of these today — a timed-out LLM call — but the type
// leaves room for the other fault paths the design mentions (malformed output).
type PassReason string

const (
	// PassTimeout records a turn skipped because the agent's LLM call exceeded
	// its timeout (Req 2.5). The GM records this as a pass with an agent fault.
	PassTimeout PassReason = "pass-timeout"
	// PassMalformed records a turn skipped because the agent produced output
	// that was not a single valid move. Included for completeness; the GM wires
	// it in task 6/7.
	PassMalformed PassReason = "pass-malformed"
)

// RatePolicy caps how many moves one agent may submit within a single turn. The
// limit is a per-turn count, never a per-second rate, so it stays deterministic
// and independent of the wall clock. A turn in Ward & Wraith gives each agent a
// single submission, so the sensible default is MaxMovesPerTurn == 1; raising it
// lets an agent chain moves within a turn if a future theme allows it.
type RatePolicy struct {
	// MaxMovesPerTurn is the maximum number of moves one agent may submit in a
	// single turn. A value <= 0 is treated as the default of 1 so a zero-value
	// policy is safe rather than permissive.
	MaxMovesPerTurn int
}

// DefaultRatePolicy is the per-turn policy used when a caller has no reason to
// override it: one move per agent per turn.
func DefaultRatePolicy() RatePolicy {
	return RatePolicy{MaxMovesPerTurn: 1}
}

// limit returns the effective per-turn move cap, applying the default for a
// non-positive configured value.
func (p RatePolicy) limit() int {
	if p.MaxMovesPerTurn <= 0 {
		return 1
	}
	return p.MaxMovesPerTurn
}

// Cost models what a single submitted move draws down from a Budget. The move
// allowance is charged by sar's own cost model (every submitted move costs one
// move); the token cost is supplied by the caller because token usage is only
// known to the llm layer, which sar must not import.
type Cost struct {
	// Moves is the number of move-allowance units this submission costs. The
	// cost model is deliberately simple: every submitted move costs exactly one.
	Moves int
	// Tokens is the LLM token cost the caller estimated for producing this move.
	// Zero is valid (e.g. a scripted mock policy that spends no tokens).
	Tokens int
}

// moveCost is sar's fixed cost model: one move-allowance unit per submission
// plus whatever token estimate the caller passed in. Keeping it a function
// documents the single place the model is defined.
func moveCost(tokenEstimate int) Cost {
	if tokenEstimate < 0 {
		tokenEstimate = 0
	}
	return Cost{Moves: 1, Tokens: tokenEstimate}
}

// Decision is the structured result of a guardrail check. Exactly one of the two
// shapes is populated: an Allowed decision (Allowed == true, Reason ==
// ReasonNone, NextBudget holding the drawn-down budget) or a Rejected decision
// (Allowed == false, Reason one of the Reason* codes, NextBudget equal to the
// unchanged budget). The GM reads Allowed to branch, Reason to fill a ledger
// KindRejected body, and NextBudget to persist the agent's remaining allowance.
type Decision struct {
	// Allowed reports whether the move cleared every guardrail.
	Allowed bool
	// Reason is ReasonNone on an Allowed decision, otherwise the first failing
	// guardrail's machine-stable code.
	Reason string
	// Cost is the estimated cost of the move under sar's cost model. On an
	// Allowed decision this is what was drawn down; on a Rejected decision it is
	// what would have been drawn down had the move been allowed.
	Cost Cost
	// NextBudget is the budget the GM should persist. On Allowed it is the
	// budget after Cost was deducted; on Rejected it is the budget unchanged (a
	// rejected move spends nothing).
	NextBudget Budget
}

// Check applies the three guardrails in the order the design fixes — allowed
// move, then budget, then rate limit — and returns the first failing reason, or
// an Allowed decision with the drawn-down budget.
//
// Parameters:
//
//   - m is the agent's manifest (its Allowed set and remaining Budget).
//   - mv is the proposed move.
//   - policy is the per-turn rate policy; a zero value means one move per turn.
//   - submittedThisTurn is how many moves this agent has already had accepted
//     this turn. The GM tracks this count; sar stays stateless. Zero for the
//     first submission of a turn.
//   - tokenEstimate is the caller's estimate of the LLM token cost of producing
//     this move; pass 0 when unknown or when the move costs no tokens.
//
// Check never mutates its inputs and never panics on bad input: an unknown move
// type simply fails the allowed-move check.
func Check(m Manifest, mv arena.Move, policy RatePolicy, submittedThisTurn, tokenEstimate int) Decision {
	cost := moveCost(tokenEstimate)

	// 1. allowed-move check.
	if !allowsMove(m.Allowed, mv.Type) {
		return Decision{Allowed: false, Reason: ReasonMoveNotAllowed, Cost: cost, NextBudget: m.Budget}
	}

	// 2. budget check.
	next, ok := m.Budget.Spend(cost.Tokens, cost.Moves)
	if !ok {
		return Decision{Allowed: false, Reason: ReasonOverBudget, Cost: cost, NextBudget: m.Budget}
	}

	// 3. rate-limit check. A submission is the (submittedThisTurn+1)-th this
	// turn; reject once that would exceed the per-turn cap.
	if submittedThisTurn < 0 {
		submittedThisTurn = 0
	}
	if submittedThisTurn+1 > policy.limit() {
		return Decision{Allowed: false, Reason: ReasonRateLimited, Cost: cost, NextBudget: m.Budget}
	}

	return Decision{Allowed: true, Reason: ReasonNone, Cost: cost, NextBudget: next}
}

// allowsMove reports whether mt appears in the allowed set. The set is tiny
// (at most five entries) so a linear scan is both fine and deterministic.
func allowsMove(allowed []arena.MoveType, mt arena.MoveType) bool {
	for _, a := range allowed {
		if a == mt {
			return true
		}
	}
	return false
}

// rejectionBody is the JSON shape sar hands the GM for a KindRejected ledger
// event body. It is defined here, next to the reason codes, so the on-disk shape
// and the codes stay together.
type rejectionBody struct {
	Agent  arena.AgentID  `json:"agent"`
	Move   arena.MoveType `json:"move"`
	Reason string         `json:"reason"`
	Cost   Cost           `json:"cost"`
}

// RejectionBody marshals a ledger-ready body for a KindRejected event describing
// this decision for the given agent and move. It is a convenience for the GM
// (task 6), which owns the actual ledger append; sar never imports ledger.
// Calling it on an Allowed decision still succeeds but is not meaningful.
func (d Decision) RejectionBody(agent arena.AgentID, move arena.MoveType) (json.RawMessage, error) {
	b, err := json.Marshal(rejectionBody{
		Agent:  agent,
		Move:   move,
		Reason: d.Reason,
		Cost:   d.Cost,
	})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

// passBody is the JSON shape for a pass/fault ledger event body (Req 2.5).
type passBody struct {
	Agent  arena.AgentID `json:"agent"`
	Reason PassReason    `json:"reason"`
}

// PassForTimeout builds a ledger-ready body recording that an agent's turn was
// taken as a pass because its LLM call exceeded its timeout (Req 2.5). The GM
// appends this as a KindAgentFault event and advances the turn without applying
// a move. The real timeout detection lives in the llm layer (task 7); this only
// fixes the representation so the GM has one place to build it.
func PassForTimeout(agent arena.AgentID) (json.RawMessage, error) {
	b, err := json.Marshal(passBody{Agent: agent, Reason: PassTimeout})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}
