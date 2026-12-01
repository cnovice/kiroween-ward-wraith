// Ledger recording for the Game Master.
//
// Every event the GM writes goes through one of the helpers here so the on-disk
// shapes stay consistent and, critically, match what package replay expects. A
// night the GM records must replay to the identical final Arena state (Req 4.4,
// the golden-replay property), which only holds if the GM and replay agree on:
//
//   - the NightStarted body shape (replay.NightStartedBody{Seed, Theme}), which
//     carries the seed replay rebuilds the World from;
//   - the Move body shape (replay.MoveBody, built via MoveBodyFromMove), which
//     replay decodes and re-applies in Seq order;
//   - the NightEnded body shape (replay.EndBody{StateHash, Winner}), whose
//     StateHash replay recomputes and compares against.
//
// Reusing replay's body types (rather than redefining parallel structs here)
// guarantees the shapes cannot drift apart.
//
// Replay re-applies only KindMove events. The GM records a KindMove solely for
// a move the Arena actually applied; rejected, passed and whistled turns are
// other event kinds replay skips. So replaying the recorded moves re-walks
// exactly the applied moves in order and lands on the same final state.
//
// Evidence tagging (Req 4.3): events whose body is computed from authoritative
// Arena state are tagged EvidenceMeasured — that is every move outcome,
// rejection, night-started/ended and outcome event. The one inferred-from-text
// case the GM produces today is the whistle body, which echoes the agent's
// proposed (not-yet-resolved) move; it is tagged EvidenceInferred.
//
// The GM is the "gm" actor on its own bookkeeping events (night started/ended,
// outcome, whistle); move and rejection events are attributed to the acting
// agent so the ledger reads as an account of who did what.
package gm

import (
	"encoding/json"
	"fmt"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/replay"
	"ward-and-wraith/internal/sar"
)

// actorGM is the ledger actor string for events the Game Master authors itself
// (as opposed to events attributed to an acting agent).
const actorGM = "gm"

// reasonNovelMove is the machine-stable rejection reason recorded when a novel
// Red move is ruled illegal (by the referee or by the absent-referee default).
const reasonNovelMove = "novel-move"

// appendEvent is the single choke point for every GM ledger write. Centralising
// it keeps the night/turn stamping and error wrapping in one place.
func (g *GM) appendEvent(actor string, kind ledger.EventKind, ev ledger.Evidence, body json.RawMessage) error {
	_, err := g.store.Append(ledger.Event{
		Night:    g.night,
		Turn:     g.turn,
		Actor:    actor,
		Kind:     kind,
		Body:     body,
		Evidence: ev,
	})
	if err != nil {
		return fmt.Errorf("gm: append %s: %w", kind, err)
	}
	return nil
}

// recordNightStarted writes the opening event carrying the seed and theme in
// the exact shape replay reads to rebuild the initial World (Req 4.4). It is
// written at turn 0 (before the first turn increments g.turn to 1).
func (g *GM) recordNightStarted() error {
	body, err := json.Marshal(replay.NightStartedBody{Seed: g.seed, Theme: g.theme})
	if err != nil {
		return fmt.Errorf("gm: marshal night_started: %w", err)
	}
	return g.appendEvent(actorGM, ledger.KindNightStarted, ledger.EvidenceMeasured, body)
}

// recordMove writes a KindMove event for a move the Arena applied. The body is
// replay's MoveBody so replay can decode and re-apply it; the measured outcome
// (reason, what changed) rides alongside in the same body under an "outcome"
// key, which replay ignores but commentary and the UI can read.
//
// The event is tagged measured: it records what the Arena actually did, not
// what the agent claimed (Req 3.1, 4.3).
func (g *GM) recordMove(id arena.AgentID, mv arena.Move, out arena.Outcome) error {
	body, err := marshalMoveBody(mv, out)
	if err != nil {
		return err
	}
	return g.appendEvent(string(id), ledger.KindMove, ledger.EvidenceMeasured, body)
}

// moveEventBody is the on-ledger body for a KindMove event. It embeds replay's
// MoveBody (so the move fields replay reads are exactly where it expects them)
// and adds the measured outcome for human-facing consumers. Because MoveBody is
// embedded, its JSON fields (actor, type, target, kind, text) sit at the top
// level of the object, which is precisely what replay.MoveBody unmarshals.
type moveEventBody struct {
	replay.MoveBody
	Outcome outcomeFields `json:"outcome"`
}

// outcomeFields is the measured result of applying a move, recorded for
// commentary/UI. Replay does not read it.
type outcomeFields struct {
	Accepted      bool     `json:"accepted"`
	Reason        string   `json:"reason"`
	Changed       []string `json:"changed,omitempty"`
	VaultBreached bool     `json:"vault_breached,omitempty"`
}

func marshalMoveBody(mv arena.Move, out arena.Outcome) (json.RawMessage, error) {
	body, err := json.Marshal(moveEventBody{
		MoveBody: replay.MoveBodyFromMove(mv),
		Outcome: outcomeFields{
			Accepted:      out.Accepted,
			Reason:        out.Reason,
			Changed:       out.Changed,
			VaultBreached: out.VaultBreached,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("gm: marshal move body: %w", err)
	}
	return body, nil
}

// recordRejected writes a KindRejected event from a guardrail Decision (Req
// 2.4). The body is sar's ready-made rejection body so the reason code and cost
// are recorded in a stable shape. A rejected move is never applied, so the
// World is unchanged; the event is tagged measured (it is the authoritative
// record that the move did not happen).
func (g *GM) recordRejected(id arena.AgentID, mv arena.Move, d sar.Decision) error {
	body, err := d.RejectionBody(id, mv.Type)
	if err != nil {
		return fmt.Errorf("gm: marshal rejection body: %w", err)
	}
	return g.appendEvent(string(id), ledger.KindRejected, ledger.EvidenceMeasured, body)
}

// rejectionReasonBody is the on-ledger body for a rejection the GM raises
// outside the sar guardrail: an Arena rejection of an otherwise-permitted move,
// or a novel move ruled illegal. It mirrors sar's rejection body shape so every
// KindRejected event reads the same way.
type rejectionReasonBody struct {
	Agent  arena.AgentID  `json:"agent"`
	Move   arena.MoveType `json:"move"`
	Reason string         `json:"reason"`
	Cost   sar.Cost       `json:"cost"`
}

// recordRejectedReason writes a KindRejected event with an explicit reason code
// (e.g. the Arena's "not-adjacent", or reasonNovelMove). Used when the rejection
// originates after the guardrail passed.
func (g *GM) recordRejectedReason(id arena.AgentID, mv arena.Move, reason string, cost sar.Cost) error {
	body, err := json.Marshal(rejectionReasonBody{
		Agent:  id,
		Move:   mv.Type,
		Reason: reason,
		Cost:   cost,
	})
	if err != nil {
		return fmt.Errorf("gm: marshal rejection body: %w", err)
	}
	return g.appendEvent(string(id), ledger.KindRejected, ledger.EvidenceMeasured, body)
}

// recordPass records a turn taken as a pass because the agent's policy timed
// out or errored (Req 2.5). The GM delegates the body shape to
// sar.PassForTimeout and appends it as a KindAgentFault event.
func (g *GM) recordPass(id arena.AgentID) error {
	body, err := sar.PassForTimeout(id)
	if err != nil {
		return fmt.Errorf("gm: marshal pass body: %w", err)
	}
	return g.appendEvent(string(id), ledger.KindAgentFault, ledger.EvidenceMeasured, body)
}

// whistleBody is the on-ledger body for a whistle raised on a novel Red move
// (Req 7.3). It echoes the agent's proposed, not-yet-resolved move, so it is
// tagged inferred (Req 4.3): it describes what the agent tried, not a measured
// outcome.
type whistleBody struct {
	Agent  arena.AgentID   `json:"agent"`
	Reason string          `json:"reason"`
	Move   replay.MoveBody `json:"move"`
}

// recordWhistle writes a KindWhistle event describing a novel Red move before
// the referee is consulted. The body is inferred evidence.
func (g *GM) recordWhistle(id arena.AgentID, mv arena.Move) error {
	body, err := json.Marshal(whistleBody{
		Agent:  id,
		Reason: reasonNovelMove,
		Move:   replay.MoveBodyFromMove(mv),
	})
	if err != nil {
		return fmt.Errorf("gm: marshal whistle body: %w", err)
	}
	return g.appendEvent(actorGM, ledger.KindWhistle, ledger.EvidenceInferred, body)
}

// outcomeBody is the human-facing result summary recorded as a KindOutcome
// event. It is distinct from the KindNightEnded event replay reads: this one is
// for commentary/UI and carries the winner, score and turn count. It is tagged
// measured (computed from final Arena state).
type outcomeBody struct {
	Winner        string `json:"winner"`
	VaultBreached bool   `json:"vault_breached"`
	Turns         int    `json:"turns"`
	Score         int    `json:"score"`
}

// recordOutcome writes the KindOutcome summary event.
func (g *GM) recordOutcome(res Result) error {
	body, err := json.Marshal(outcomeBody{
		Winner:        string(res.Winner),
		VaultBreached: res.VaultBreached,
		Turns:         res.Turns,
		Score:         res.Score,
	})
	if err != nil {
		return fmt.Errorf("gm: marshal outcome body: %w", err)
	}
	return g.appendEvent(actorGM, ledger.KindOutcome, ledger.EvidenceMeasured, body)
}

// recordNightEnded writes the closing event in the exact shape replay reads to
// verify the final state hash (Req 4.4). Its StateHash is replay.StateHash of
// the final World, so replay's recomputed hash matches by construction.
func (g *GM) recordNightEnded(res Result) error {
	body, err := json.Marshal(replay.EndBody{
		StateHash: res.StateHash,
		Winner:    string(res.Winner),
	})
	if err != nil {
		return fmt.Errorf("gm: marshal night_ended body: %w", err)
	}
	return g.appendEvent(actorGM, ledger.KindNightEnded, ledger.EvidenceMeasured, body)
}
