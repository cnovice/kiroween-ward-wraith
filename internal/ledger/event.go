// Package ledger implements an append-only, hash-chained event log backed by
// SQLite. Every event is linked to its predecessor by a SHA-256 hash computed
// over a deterministic serialization of the event, so that altering any stored
// event breaks the chain and is detected by Verify.
//
// This is an engine package: it must not import llm, web, or crew.
package ledger

import (
	"encoding/json"
	"fmt"
)

// EventKind is a typed enum identifying the category of a ledger event.
type EventKind string

// Event kinds. These cover the categories Requirement 4.1 requires us to
// append: moves, rejections, outcomes, referee actions, and playbook
// promotions, plus the night lifecycle and whistle/fault events referenced by
// the design.
const (
	KindNightStarted EventKind = "night_started"
	KindNightEnded   EventKind = "night_ended"
	KindMove         EventKind = "move"
	KindRejected     EventKind = "rejected"
	KindOutcome      EventKind = "outcome"
	KindWhistle      EventKind = "whistle"
	KindRefereeAct   EventKind = "referee_action"
	KindPromoted     EventKind = "promoted"
	KindAgentFault   EventKind = "agent_fault"
	KindInvalidNight EventKind = "invalid_night"
)

// String returns the kind's canonical string form.
func (k EventKind) String() string { return string(k) }

// Evidence tags how an event's body was established. Requirement 4.3 requires
// each event be tagged as measured (derived from Arena state) or inferred
// (derived from agent text).
type Evidence string

const (
	// EvidenceMeasured marks an event whose body was computed from
	// authoritative Arena state.
	EvidenceMeasured Evidence = "measured"
	// EvidenceInferred marks an event whose body was derived from agent text
	// or other non-authoritative sources.
	EvidenceInferred Evidence = "inferred"
)

// String returns the evidence tag's canonical string form.
func (e Evidence) String() string { return string(e) }

// Valid reports whether the evidence tag is one of the two allowed values.
func (e Evidence) Valid() bool {
	return e == EvidenceMeasured || e == EvidenceInferred
}

// Event is a single entry in the ledger. Seq, PrevHash, and Hash are assigned
// by Append; callers populate the remaining fields.
//
// The hash is sha256(PrevHash || canonical(event without Hash)). See
// canonicalBytes for the exact deterministic serialization.
type Event struct {
	Seq      uint64          `json:"seq"`
	Night    int             `json:"night"`
	Turn     int             `json:"turn"`
	Actor    string          `json:"actor"` // agent id, or "human", or "gm"
	Kind     EventKind       `json:"kind"`
	Body     json.RawMessage `json:"body"`
	Evidence Evidence        `json:"evidence"`
	PrevHash [32]byte        `json:"prev_hash"`
	Hash     [32]byte        `json:"hash"`
}

// canonicalInput is the deterministic, Hash-excluded projection of an Event
// used as hash input. Field order is fixed by the struct definition and JSON
// object keys are emitted in struct-field order by encoding/json, so the
// serialization does not depend on Go map iteration order.
type canonicalInput struct {
	Seq      uint64          `json:"seq"`
	Night    int             `json:"night"`
	Turn     int             `json:"turn"`
	Actor    string          `json:"actor"`
	Kind     EventKind       `json:"kind"`
	Body     json.RawMessage `json:"body"`
	Evidence Evidence        `json:"evidence"`
	PrevHash [32]byte        `json:"prev_hash"`
}

// canonicalBytes returns the deterministic serialization of e excluding its
// Hash field. Body is normalized through json.Marshal of a RawMessage, which
// preserves the exact bytes the caller supplied; callers that need stable
// bodies should supply already-canonical JSON.
func canonicalBytes(e Event) ([]byte, error) {
	body := e.Body
	if len(body) == 0 {
		body = json.RawMessage("null")
	}
	in := canonicalInput{
		Seq:      e.Seq,
		Night:    e.Night,
		Turn:     e.Turn,
		Actor:    e.Actor,
		Kind:     e.Kind,
		Body:     body,
		Evidence: e.Evidence,
		PrevHash: e.PrevHash,
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("ledger: canonicalize event seq=%d: %w", e.Seq, err)
	}
	return b, nil
}
