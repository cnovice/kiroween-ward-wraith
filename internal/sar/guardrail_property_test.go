package sar

import (
	"testing"

	"pgregory.net/rapid"

	"ward-and-wraith/internal/arena"
)

// allMoveTypes is the closed set of the five Arena move types. P4 reasons about
// move types inside this set (a disallowed one of the five) and, for an extra
// bit of rigor, about an unknown type outside it: both are "not in Allowed" and
// both must be rejected move-not-allowed.
var allMoveTypes = []arena.MoveType{
	arena.MoveLook, arena.MoveMove, arena.MoveProbe, arena.MoveAct, arena.MoveReport,
}

// drawAllowedSubset draws a non-empty PROPER subset of the five move types to
// use as a manifest's Allowed set. "Non-empty" so the manifest is realistic
// (Register requires a non-empty Allowed) and "proper" so there is always at
// least one of the five left over to serve as a disallowed input for P4. It
// returns the chosen allowed set and the complementary set of the five types
// that are not allowed.
func drawAllowedSubset(rt *rapid.T) (allowed, disallowed []arena.MoveType) {
	// One include/exclude bit per move type. Retry until the mask is a proper
	// non-empty subset (at least one in, at least one out). With five bits this
	// rejects only the all-in and all-out masks, so it terminates immediately.
	mask := rapid.SliceOfN(rapid.Bool(), len(allMoveTypes), len(allMoveTypes)).
		Filter(func(bits []bool) bool {
			var in, out int
			for _, b := range bits {
				if b {
					in++
				} else {
					out++
				}
			}
			return in >= 1 && out >= 1
		}).
		Draw(rt, "allowedMask")

	for i, b := range mask {
		if b {
			allowed = append(allowed, allMoveTypes[i])
		} else {
			disallowed = append(disallowed, allMoveTypes[i])
		}
	}
	return allowed, disallowed
}

// drawManifest builds a manifest with a given Allowed set, a GENEROUS budget and
// an otherwise valid shape. The budget is deliberately large so the budget gate
// never masks the allowed-move gate we are probing in P4; the rate policy is
// supplied separately by each property.
func drawManifest(rt *rapid.T, allowed []arena.MoveType) Manifest {
	team := rapid.SampledFrom([]arena.Team{arena.TeamRed, arena.TeamBlue, arena.TeamNeutral}).
		Draw(rt, "team")
	// Generous, always-affordable budget: far more than one move's cost plus any
	// token estimate we draw below.
	tokens := rapid.IntRange(10_000, 1_000_000).Draw(rt, "budgetTokens")
	moves := rapid.IntRange(100, 10_000).Draw(rt, "budgetMoves")
	return Manifest{
		ID:       arena.AgentID(rapid.StringMatching(`[a-z]{1,8}-[a-z]{1,8}`).Draw(rt, "agentID")),
		Team:     team,
		Role:     RoleScout,
		Persona:  "a drifting shade",
		Allowed:  allowed,
		Budget:   Budget{Tokens: tokens, Moves: moves},
		Playbook: PlaybookRef{Team: team, Version: 1},
	}
}

// moveOfType returns a plausibly-shaped move of the given type for the agent.
// The exact target/kind/text are irrelevant to the allowed-move gate (Check
// only inspects Type for that gate), so we keep them minimal but valid-looking.
func moveOfType(agent arena.AgentID, mt arena.MoveType) arena.Move {
	return arena.Move{Actor: agent, Type: mt}
}

// TestP4_GuardrailClosure_DisallowedMoveRejectedBudgetUntouched is the core P4
// property: for any manifest and any move whose type is NOT in Allowed, the
// guardrail rejects it with ReasonMoveNotAllowed and spends nothing.
//
// World-unchanged interpretation at the guardrail layer: P4 (Req 2.4) states the
// GM rejects such a move and the World is unchanged. sar.Check is the layer that
// DECIDES the rejection; the GM, on a Rejected decision, never calls arena.Apply
// and so never mutates the World. The directly observable consequence of "the
// World is unchanged" at this boundary is that nothing is drawn down:
// Decision.NextBudget equals the manifest's original Budget (a rejected move
// never reaches Apply and never spends budget). We assert exactly that here.
// The end-to-end "arena.World bytes unchanged" flavor is covered by the GM's own
// tests (internal/gm), which own the Check → Apply seam; this property stays at
// the guardrail boundary that sar is responsible for, and deliberately does not
// import gm (engine dependency direction: gm imports sar, not the reverse).
//
// The disallowed move type is drawn either from the complement of Allowed within
// the five known types OR as an entirely unknown type. Both are valid P4 inputs
// because both are "not in Allowed", and both must be rejected move-not-allowed.
//
// Validates: Requirement 2.4 (P4 Guardrail closure)
func TestP4_GuardrailClosure_DisallowedMoveRejectedBudgetUntouched(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		allowed, disallowed := drawAllowedSubset(rt)
		m := drawManifest(rt, allowed)

		// Draw a move type that is provably NOT in Allowed: either one of the
		// known five that we left out, or a fresh unknown type.
		useUnknown := rapid.Bool().Draw(rt, "useUnknownType")
		var mt arena.MoveType
		if useUnknown {
			// A generated string that cannot collide with any of the five
			// reserved type names (they are all lowercase ascii words).
			mt = arena.MoveType("x-" + rapid.StringMatching(`[a-z]{1,10}`).Draw(rt, "unknownType"))
		} else {
			mt = rapid.SampledFrom(disallowed).Draw(rt, "disallowedKnownType")
		}

		// Permissive rate policy and submittedThisTurn=0 so neither the rate gate
		// nor the budget gate can be the reason; only the allowed-move gate can
		// fire. The budget from drawManifest is generous by construction.
		policy := RatePolicy{MaxMovesPerTurn: 1_000}
		tokenEstimate := rapid.IntRange(0, 500).Draw(rt, "tokenEstimate")

		original := m.Budget
		d := Check(m, moveOfType(m.ID, mt), policy, 0, tokenEstimate)

		if d.Allowed {
			t.Fatalf("disallowed type %q (allowed=%v) must be rejected, got Allowed", mt, allowed)
		}
		if d.Reason != ReasonMoveNotAllowed {
			t.Fatalf("reason = %q, want %q (type %q not in allowed=%v)",
				d.Reason, ReasonMoveNotAllowed, mt, allowed)
		}
		// World-unchanged analogue: a rejected move draws nothing down.
		if d.NextBudget != original {
			t.Fatalf("rejected move spent budget: next=%+v original=%+v", d.NextBudget, original)
		}
	})
}

// TestP4_GuardrailClosure_AllowedMovePasses is the complementary half that makes
// closure exact: for any manifest and any move whose type IS in Allowed, with a
// generous budget and a permissive rate and no prior submissions this turn, the
// guardrail does NOT reject it. This proves the allowed-move gate admits exactly
// the Allowed set — it is not accidentally narrower (which would let it reject a
// permitted move for the wrong reason).
//
// Validates: Requirement 2.4 (P4 Guardrail closure)
func TestP4_GuardrailClosure_AllowedMovePasses(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		allowed, _ := drawAllowedSubset(rt)
		m := drawManifest(rt, allowed)

		// Pick any allowed type.
		mt := rapid.SampledFrom(allowed).Draw(rt, "allowedType")

		policy := RatePolicy{MaxMovesPerTurn: 1_000}
		tokenEstimate := rapid.IntRange(0, 500).Draw(rt, "tokenEstimate")

		d := Check(m, moveOfType(m.ID, mt), policy, 0, tokenEstimate)

		if !d.Allowed {
			t.Fatalf("allowed type %q (allowed=%v) was rejected: %+v", mt, allowed, d)
		}
		if d.Reason != ReasonNone {
			t.Fatalf("allowed decision reason = %q, want ReasonNone", d.Reason)
		}
	})
}

// TestP4_GuardrailClosure_OrderingAllowedMoveWins confirms the documented check
// order under rapid: when a move is BOTH disallowed AND over budget, the
// allowed-move gate is evaluated first, so the reason is always
// ReasonMoveNotAllowed and the (zero) budget is still left untouched. This pins
// closure to the allowed-move gate specifically rather than to budget.
//
// Validates: Requirement 2.4 (P4 Guardrail closure)
func TestP4_GuardrailClosure_OrderingAllowedMoveWins(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		allowed, disallowed := drawAllowedSubset(rt)
		m := drawManifest(rt, allowed)
		// Starve the budget so the budget gate would also fail if it were reached.
		m.Budget = Budget{Tokens: 0, Moves: 0}

		mt := rapid.SampledFrom(disallowed).Draw(rt, "disallowedKnownType")
		// Also push past a tight rate cap so the rate gate would fail too.
		policy := RatePolicy{MaxMovesPerTurn: 1}
		tokenEstimate := rapid.IntRange(1, 10_000).Draw(rt, "tokenEstimate")

		original := m.Budget
		d := Check(m, moveOfType(m.ID, mt), policy, 5, tokenEstimate)

		if d.Allowed {
			t.Fatalf("disallowed type %q must be rejected regardless of budget/rate", mt)
		}
		if d.Reason != ReasonMoveNotAllowed {
			t.Fatalf("allowed-move gate must win ordering, got reason %q", d.Reason)
		}
		if d.NextBudget != original {
			t.Fatalf("rejected move spent budget: next=%+v original=%+v", d.NextBudget, original)
		}
	})
}
