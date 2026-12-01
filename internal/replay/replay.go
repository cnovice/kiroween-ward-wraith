// Package replay reconstructs the final Arena state of a recorded night by
// walking its ledger and verifies that it matches the state hash recorded at
// the end of the night (Requirement 4.4).
//
// Replay is deterministic by construction: it rebuilds the World from the seed
// carried in the night's NightStarted event, re-applies every recorded move in
// Seq order, computes a canonical hash of the resulting arena.Snapshot, and
// compares it to the hash recorded in the night's NightEnded (or Outcome)
// event. Because the arena engine is a pure function of (state, move) and the
// ledger is append-only and hash-chained, the recomputed hash is a fixed
// function of the ledger's bytes.
//
// Integrity over availability: replay first calls the ledger's Verify so a
// tampered or broken chain aborts before any state is reconstructed.
//
// # The WorldFactory seam
//
// The arena needs its static map (nodes, edges, vulnerabilities) to build the
// initial World, but that map lives in package manor, which is built in a later
// task. To avoid coupling replay to manor before it exists — and to keep the
// engine dependency rules clean — replay takes a WorldFactory: a function that,
// given the night's seed, returns the initial World. Task 3/6 can wire the real
// manor map by passing a factory that calls manor's constructor; tests pass a
// factory that builds a small hand-made World. The seed is always read from the
// ledger's NightStarted event, never from the caller, so the factory only needs
// to supply the static map and starting actors.
//
// This is an engine package: it imports arena and ledger only. It must not
// import llm, web, or crew.
package replay

import (
	"encoding/json"
	"errors"
	"fmt"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
)

// WorldFactory builds the initial World for a night from the seed recorded in
// that night's NightStarted event. Implementations supply the static map and
// starting actors (e.g. from package manor); the seed is authoritative and
// comes from the ledger, not the caller.
type WorldFactory func(seed int64) (*arena.World, error)

// NightStartedBody is the JSON shape stored in a KindNightStarted event's Body.
// It carries the per-night seed replay needs to rebuild a deterministic World.
// Additional themed fields (e.g. "theme") may be present and are ignored here.
type NightStartedBody struct {
	Seed  int64  `json:"seed"`
	Theme string `json:"theme,omitempty"`
}

// MoveBody is the JSON shape stored in a KindMove event's Body. It is a
// transport-level mirror of arena.Move: the fields a move needs to be re-applied
// deterministically during replay.
type MoveBody struct {
	Actor  string `json:"actor"`
	Type   string `json:"type"`
	Target string `json:"target,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Text   string `json:"text,omitempty"`
}

// Move converts the transport body into an arena.Move.
func (b MoveBody) Move() arena.Move {
	return arena.Move{
		Actor:  arena.AgentID(b.Actor),
		Type:   arena.MoveType(b.Type),
		Target: arena.NodeID(b.Target),
		Kind:   arena.ActKind(b.Kind),
		Text:   b.Text,
	}
}

// MoveBodyFromMove builds the transport body for a move. Recorders (the GM, and
// replay's own tests) use this so the on-ledger shape stays consistent.
func MoveBodyFromMove(m arena.Move) MoveBody {
	return MoveBody{
		Actor:  string(m.Actor),
		Type:   string(m.Type),
		Target: string(m.Target),
		Kind:   string(m.Kind),
		Text:   m.Text,
	}
}

// EndBody is the JSON shape stored in the event that closes a night
// (KindNightEnded, or KindOutcome when no explicit NightEnded is recorded). Its
// StateHash field is the hex-encoded SHA-256 of the final arena.Snapshot, which
// replay recomputes and compares against. Other fields (winner, score) may be
// present and are ignored here.
type EndBody struct {
	StateHash string `json:"state_hash"`
	Winner    string `json:"winner,omitempty"`
}

// Sentinel errors returned (wrapped) by Replay so callers can classify failures.
var (
	// ErrBrokenChain is returned when the ledger fails its integrity check
	// before replay begins. Integrity takes priority over availability.
	ErrBrokenChain = errors.New("replay: ledger integrity check failed")
	// ErrNoNightStarted is returned when the ledger has no NightStarted event
	// to seed the World from.
	ErrNoNightStarted = errors.New("replay: no night_started event")
	// ErrNoRecordedHash is returned when the ledger records no final state hash
	// to compare against (no night_ended/outcome event carrying state_hash).
	ErrNoRecordedHash = errors.New("replay: no recorded final state hash")
	// ErrMismatch is returned when the recomputed final state hash does not
	// match the hash recorded in the ledger.
	ErrMismatch = errors.New("replay: final state hash mismatch")
	// ErrBadBody is returned when an event body cannot be decoded.
	ErrBadBody = errors.New("replay: malformed event body")
)

// Result is the outcome of a replay.
type Result struct {
	// Seed is the per-night seed read from the NightStarted event.
	Seed int64
	// MovesApplied counts the KindMove events re-applied to the World.
	MovesApplied int
	// Recomputed is the hex-encoded final state hash replay computed.
	Recomputed string
	// Recorded is the hex-encoded final state hash read from the ledger.
	Recorded string
	// Final is the reconstructed final Snapshot.
	Final arena.Snapshot
}

// Match reports whether the recomputed hash equals the recorded hash.
func (r Result) Match() bool { return r.Recomputed != "" && r.Recomputed == r.Recorded }

// ReplayFile opens the ledger at path and replays it with factory. It is a thin
// convenience wrapper over Replay for the common "replay a file on disk" case
// used by the CLI.
func ReplayFile(path string, factory WorldFactory) (Result, error) {
	store, err := ledger.Open(path)
	if err != nil {
		return Result{}, fmt.Errorf("replay: open ledger %q: %w", path, err)
	}
	defer store.Close()
	return Replay(store, factory)
}

// Replay reconstructs the final Arena state from store and verifies it against
// the recorded final state hash.
//
// Steps:
//  1. Verify the chain. A broken chain aborts with ErrBrokenChain before any
//     state is rebuilt.
//  2. Read the seed from the first NightStarted event and build the initial
//     World via factory.
//  3. Re-apply every KindMove event in Seq order. A move the arena rejects is
//     not fatal — rejections are a legitimate recorded outcome — so replay
//     applies it and moves on; the arena leaves the World unchanged for a
//     rejected move, exactly as it did when the night was recorded.
//  4. Hash the final Snapshot and compare it to the recorded state hash. A
//     mismatch (or a missing recorded hash) is an error.
func Replay(store *ledger.Store, factory WorldFactory) (Result, error) {
	if factory == nil {
		return Result{}, errors.New("replay: nil WorldFactory")
	}

	if err := store.Verify(); err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrBrokenChain, err)
	}

	events, err := store.All()
	if err != nil {
		return Result{}, fmt.Errorf("replay: read events: %w", err)
	}

	var (
		started  bool
		seed     int64
		world    *arena.World
		result   Result
		recorded string
		haveHash bool
	)

	for _, e := range events {
		switch e.Kind {
		case ledger.KindNightStarted:
			if started {
				// A second NightStarted would mean more than one night is
				// interleaved in this ledger; replay handles a single night.
				continue
			}
			var nb NightStartedBody
			if err := json.Unmarshal(nonEmpty(e.Body), &nb); err != nil {
				return Result{}, fmt.Errorf("%w: night_started seq=%d: %v", ErrBadBody, e.Seq, err)
			}
			seed = nb.Seed
			w, err := factory(seed)
			if err != nil {
				return Result{}, fmt.Errorf("replay: build world (seed=%d): %w", seed, err)
			}
			if w == nil {
				return Result{}, fmt.Errorf("replay: WorldFactory returned nil world for seed %d", seed)
			}
			world = w
			started = true
			result.Seed = seed

		case ledger.KindMove:
			if !started {
				return Result{}, fmt.Errorf("replay: move at seq=%d before night_started", e.Seq)
			}
			var mb MoveBody
			if err := json.Unmarshal(nonEmpty(e.Body), &mb); err != nil {
				return Result{}, fmt.Errorf("%w: move seq=%d: %v", ErrBadBody, e.Seq, err)
			}
			// Apply deterministically. A rejection is not fatal: the arena
			// leaves the World unchanged and reports it, mirroring how the
			// move resolved when the night was first recorded.
			_, _ = world.Apply(mb.Move())
			result.MovesApplied++

		case ledger.KindNightEnded, ledger.KindOutcome:
			var eb EndBody
			if err := json.Unmarshal(nonEmpty(e.Body), &eb); err != nil {
				return Result{}, fmt.Errorf("%w: %s seq=%d: %v", ErrBadBody, e.Kind, e.Seq, err)
			}
			if eb.StateHash != "" {
				// A NightEnded hash wins over an Outcome hash if both appear.
				if e.Kind == ledger.KindNightEnded || !haveHash {
					recorded = eb.StateHash
					haveHash = true
				}
			}
		}
	}

	if !started {
		return Result{}, ErrNoNightStarted
	}

	final := world.Snapshot()
	hash := final.Hash()
	result.Final = final
	result.Recomputed = hashHex(hash)
	result.Recorded = recorded

	if !haveHash {
		return result, ErrNoRecordedHash
	}
	if result.Recomputed != recorded {
		return result, fmt.Errorf("%w: recomputed %s != recorded %s", ErrMismatch, result.Recomputed, recorded)
	}
	return result, nil
}

// nonEmpty returns b, or JSON null when b is empty, so json.Unmarshal of an
// empty body decodes to the zero value instead of erroring.
func nonEmpty(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("null")
	}
	return b
}
