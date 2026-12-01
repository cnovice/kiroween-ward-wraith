package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"

	_ "modernc.org/sqlite"
)

// allKinds is the full set of real EventKind constants, used by the generator
// so drawn events span every category the ledger stores.
var allKinds = []EventKind{
	KindNightStarted,
	KindNightEnded,
	KindMove,
	KindRejected,
	KindOutcome,
	KindWhistle,
	KindRefereeAct,
	KindPromoted,
	KindAgentFault,
	KindInvalidNight,
}

var allEvidence = []Evidence{EvidenceMeasured, EvidenceInferred}

// genEvent draws a single, Append-valid event: random night/turn/actor, a kind
// from the real EventKind constants, a measured|inferred evidence tag, and a
// small random JSON object body. Seq/PrevHash/Hash are left zero because Append
// assigns them.
func genEvent(rt *rapid.T) Event {
	kind := allKinds[rapid.IntRange(0, len(allKinds)-1).Draw(rt, "kind")]
	evidence := allEvidence[rapid.IntRange(0, 1).Draw(rt, "evidence")]
	actor := rapid.SampledFrom([]string{"gm", "human", "red-1", "red-2", "blue-1", "blue-2"}).
		Draw(rt, "actor")
	night := rapid.IntRange(1, 7).Draw(rt, "night")
	turn := rapid.IntRange(0, 40).Draw(rt, "turn")

	// Small random JSON object body so bodies vary across the drawn sequence.
	key := rapid.SampledFrom([]string{"to", "reason", "score", "theme", "decision"}).
		Draw(rt, "bodyKey")
	val := rapid.IntRange(0, 999).Draw(rt, "bodyVal")
	body, _ := json.Marshal(map[string]int{key: val})

	return Event{
		Night:    night,
		Turn:     turn,
		Actor:    actor,
		Kind:     kind,
		Evidence: evidence,
		Body:     json.RawMessage(body),
	}
}

// genEvents draws a sequence of 1..20 Append-valid events.
func genEvents(rt *rapid.T) []Event {
	n := rapid.IntRange(1, 20).Draw(rt, "n")
	events := make([]Event, n)
	for i := 0; i < n; i++ {
		events[i] = genEvent(rt)
	}
	return events
}

// TestP5LedgerChainIntact is the "verification passes" half of P5: for any
// drawn sequence of valid events, appending them all and calling Verify()
// returns nil. An in-memory store is sufficient here.
//
// Validates: Requirement 4.2 (P5 Ledger chain)
func TestP5LedgerChainIntact(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		events := genEvents(rt)

		s, err := OpenMemory()
		if err != nil {
			rt.Fatalf("OpenMemory: %v", err)
		}
		defer s.Close()

		for i, e := range events {
			if _, err := s.Append(e); err != nil {
				rt.Fatalf("Append event %d: %v", i, err)
			}
		}
		if err := s.Verify(); err != nil {
			rt.Fatalf("Verify on intact chain of %d events: %v", len(events), err)
		}
	})
}

// corruptField names the out-of-band mutations the tamper half can apply.
type corruptField int

const (
	corruptBody corruptField = iota
	corruptActor
	corruptEvidence
	corruptPrevHash
	corruptHash
)

// TestP5LedgerChainTamperDetected is the "flip any byte" half of P5: for any
// drawn sequence, appending to an on-disk store then applying a single
// out-of-band mutation to ANY stored event (its body, actor, evidence, or a
// byte of prev_hash / hash) makes Verify() return a non-nil error — a
// *VerifyError.
//
// The store exposes no mutation API by design, so the tamper reaches around it
// with a raw sqlite UPDATE, mirroring ledger_test.go's tamper() helper. rapid
// drives which event (random Seq in 1..N) and which field/byte is corrupted so
// the property covers the whole space rather than one hand-picked case.
//
// Validates: Requirement 4.2 (P5 Ledger chain)
func TestP5LedgerChainTamperDetected(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		events := genEvents(rt)
		n := len(events)

		path := filepath.Join(t.TempDir(), "ledger.db")
		s, err := Open(path)
		if err != nil {
			rt.Fatalf("Open: %v", err)
		}
		stored := make([]Event, 0, n)
		for i, e := range events {
			got, err := s.Append(e)
			if err != nil {
				rt.Fatalf("Append event %d: %v", i, err)
			}
			stored = append(stored, got)
		}
		if err := s.Verify(); err != nil {
			rt.Fatalf("Verify before tamper: %v", err)
		}
		if err := s.Close(); err != nil {
			rt.Fatalf("Close: %v", err)
		}

		// Pick a random stored event and a random field to corrupt.
		seq := uint64(rapid.IntRange(1, n).Draw(rt, "seq"))
		target := stored[seq-1]
		field := corruptField(rapid.IntRange(int(corruptBody), int(corruptHash)).Draw(rt, "field"))

		// Each branch guarantees an ACTUAL change to the stored value, either by
		// drawing a replacement constrained to differ, or by XOR-flipping a byte
		// (XOR with a non-zero mask always changes the byte).
		switch field {
		case corruptBody:
			oldBody := string(target.Body)
			// Draw a fresh body that differs from the stored one.
			var newBody string
			for {
				key := rapid.SampledFrom([]string{"to", "reason", "score", "theme", "decision", "tampered"}).
					Draw(rt, "newBodyKey")
				val := rapid.IntRange(1000, 9999).Draw(rt, "newBodyVal")
				b, _ := json.Marshal(map[string]int{key: val})
				newBody = string(b)
				if newBody != oldBody {
					break
				}
			}
			tamperP5(rt, path, `UPDATE events SET body = ? WHERE seq = ?`, []byte(newBody), seq)

		case corruptActor:
			newActor := rapid.SampledFrom([]string{"impostor", "ghost", "intruder", "wraith-x"}).
				Draw(rt, "newActor")
			if newActor == target.Actor {
				newActor += "-tampered"
			}
			tamperP5(rt, path, `UPDATE events SET actor = ? WHERE seq = ?`, newActor, seq)

		case corruptEvidence:
			// Flip the evidence tag to the other valid value (always a change).
			newEvidence := EvidenceMeasured
			if target.Evidence == EvidenceMeasured {
				newEvidence = EvidenceInferred
			}
			tamperP5(rt, path, `UPDATE events SET evidence = ? WHERE seq = ?`, string(newEvidence), seq)

		case corruptPrevHash:
			h := target.PrevHash
			pos := rapid.IntRange(0, len(h)-1).Draw(rt, "prevHashByte")
			mask := byte(rapid.IntRange(1, 255).Draw(rt, "prevHashMask")) // non-zero => real flip
			h[pos] ^= mask
			tamperP5(rt, path, `UPDATE events SET prev_hash = ? WHERE seq = ?`, h[:], seq)

		case corruptHash:
			h := target.Hash
			pos := rapid.IntRange(0, len(h)-1).Draw(rt, "hashByte")
			mask := byte(rapid.IntRange(1, 255).Draw(rt, "hashMask")) // non-zero => real flip
			h[pos] ^= mask
			tamperP5(rt, path, `UPDATE events SET hash = ? WHERE seq = ?`, h[:], seq)
		}

		s2, err := Open(path)
		if err != nil {
			rt.Fatalf("reopen: %v", err)
		}
		defer s2.Close()

		err = s2.Verify()
		if err == nil {
			rt.Fatalf("Verify passed after corrupting field %d of seq=%d (of %d), want failure",
				field, seq, n)
		}
		var ve *VerifyError
		if !errors.As(err, &ve) {
			rt.Fatalf("Verify returned %T (%v), want *VerifyError", err, err)
		}
	})
}

// tamperP5 opens the on-disk SQLite file directly and runs an out-of-band
// update, mirroring ledger_test.go's tamper() but taking the seq as a bound
// parameter so the property can target a randomly chosen event.
func tamperP5(rt *rapid.T, path, query string, arg any, seq uint64) {
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		rt.Fatalf("tamper open: %v", err)
	}
	defer raw.Close()
	res, err := raw.Exec(query, arg, seq)
	if err != nil {
		rt.Fatalf("tamper exec: %v", err)
	}
	// Guard: the UPDATE must have hit exactly the one targeted row, otherwise
	// the "corruption" was a no-op and the assertion below would be bogus.
	if affected, err := res.RowsAffected(); err == nil && affected != 1 {
		rt.Fatalf("tamper affected %d rows, want 1 (seq=%d)", affected, seq)
	}
}
