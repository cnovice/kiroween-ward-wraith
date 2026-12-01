package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// sampleEvents returns a small, representative sequence of events spanning the
// categories Requirement 4.1 lists (move, rejection, outcome, referee action,
// promotion) and both evidence tags.
func sampleEvents() []Event {
	return []Event{
		{Night: 1, Turn: 0, Actor: "gm", Kind: KindNightStarted, Evidence: EvidenceMeasured, Body: json.RawMessage(`{"theme":"the-open-window","seed":42}`)},
		{Night: 1, Turn: 1, Actor: "red-1", Kind: KindMove, Evidence: EvidenceMeasured, Body: json.RawMessage(`{"to":"annex"}`)},
		{Night: 1, Turn: 1, Actor: "red-2", Kind: KindRejected, Evidence: EvidenceInferred, Body: json.RawMessage(`{"reason":"move not in catalog"}`)},
		{Night: 1, Turn: 2, Actor: "human", Kind: KindRefereeAct, Evidence: EvidenceInferred, Body: json.RawMessage(`{"action":"ruling","decision":"reject"}`)},
		{Night: 1, Turn: 20, Actor: "gm", Kind: KindOutcome, Evidence: EvidenceMeasured, Body: json.RawMessage(`{"winner":"blue","score":7}`)},
		{Night: 1, Turn: 20, Actor: "gm", Kind: KindPromoted, Evidence: EvidenceMeasured, Body: json.RawMessage(`{"team":"blue","version":2}`)},
	}
}

func appendAll(t *testing.T, s *Store, events []Event) []Event {
	t.Helper()
	stored := make([]Event, 0, len(events))
	for i, e := range events {
		got, err := s.Append(e)
		if err != nil {
			t.Fatalf("Append event %d: %v", i, err)
		}
		stored = append(stored, got)
	}
	return stored
}

func TestAppendAndReadBackInOrder(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer s.Close()

	want := sampleEvents()
	stored := appendAll(t, s, want)

	// Seq is assigned 1..N contiguously.
	for i, e := range stored {
		if got, want := e.Seq, uint64(i+1); got != want {
			t.Errorf("stored[%d].Seq = %d, want %d", i, got, want)
		}
	}
	// Genesis PrevHash is the zero hash.
	if stored[0].PrevHash != zeroHash {
		t.Errorf("genesis PrevHash = %x, want zero", stored[0].PrevHash)
	}
	// Each subsequent event chains to the previous hash.
	for i := 1; i < len(stored); i++ {
		if stored[i].PrevHash != stored[i-1].Hash {
			t.Errorf("event %d PrevHash does not match event %d Hash", i, i-1)
		}
	}

	got, err := s.All()
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("All returned %d events, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i].Seq != uint64(i+1) {
			t.Errorf("All()[%d].Seq = %d, want %d", i, got[i].Seq, i+1)
		}
		if got[i].Kind != want[i].Kind {
			t.Errorf("All()[%d].Kind = %q, want %q", i, got[i].Kind, want[i].Kind)
		}
		if got[i].Actor != want[i].Actor {
			t.Errorf("All()[%d].Actor = %q, want %q", i, got[i].Actor, want[i].Actor)
		}
		if string(got[i].Body) != string(want[i].Body) {
			t.Errorf("All()[%d].Body = %s, want %s", i, got[i].Body, want[i].Body)
		}
	}

	n, err := s.Len()
	if err != nil {
		t.Fatalf("Len: %v", err)
	}
	if n != len(want) {
		t.Errorf("Len = %d, want %d", n, len(want))
	}
}

func TestVerifyPassesOnIntactChain(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer s.Close()

	appendAll(t, s, sampleEvents())

	if err := s.Verify(); err != nil {
		t.Fatalf("Verify on intact chain: %v", err)
	}
}

func TestVerifyEmptyLedger(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer s.Close()

	if err := s.Verify(); err != nil {
		t.Fatalf("Verify on empty ledger: %v", err)
	}
}

// TestVerifyFailsOnTamperedBody writes a ledger to disk, then mutates a stored
// event's body out-of-band (the Store exposes no update API by design) and
// confirms Verify reports the chain as broken.
func TestVerifyFailsOnTamperedBody(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.db")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	appendAll(t, s, sampleEvents())
	if err := s.Verify(); err != nil {
		t.Fatalf("Verify before tamper: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Tamper: flip the body of event seq=2 directly in the database.
	tamper(t, path, `UPDATE events SET body = ? WHERE seq = 2`, []byte(`{"to":"vault"}`))

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()

	err = s2.Verify()
	if err == nil {
		t.Fatal("Verify passed on tampered body, want failure")
	}
	var ve *VerifyError
	if !errors.As(err, &ve) {
		t.Fatalf("Verify returned %T (%v), want *VerifyError", err, err)
	}
	if ve.Seq != 2 {
		t.Errorf("VerifyError.Seq = %d, want 2", ve.Seq)
	}
}

// TestVerifyFailsOnTamperedHash flips a single byte of a stored hash and
// confirms Verify fails. This exercises the "flip any byte" requirement
// directly against the hash column.
func TestVerifyFailsOnTamperedHash(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.db")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	stored := appendAll(t, s, sampleEvents())
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Flip one byte of the stored hash for seq=3.
	h := stored[2].Hash
	h[0] ^= 0x01
	tamper(t, path, `UPDATE events SET hash = ? WHERE seq = 3`, h[:])

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()

	if err := s2.Verify(); err == nil {
		t.Fatal("Verify passed on tampered hash, want failure")
	}
}

// TestVerifyFailsOnTamperedActor flips a non-hash field to confirm Verify
// catches alterations to any part of the canonical input, not just the body.
func TestVerifyFailsOnTamperedActor(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.db")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	appendAll(t, s, sampleEvents())
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	tamper(t, path, `UPDATE events SET actor = ? WHERE seq = 4`, "impostor")

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()

	if err := s2.Verify(); err == nil {
		t.Fatal("Verify passed on tampered actor, want failure")
	}
}

// TestEvidenceTaggingRoundTrips confirms both evidence tags survive a write and
// read-back unchanged, and that an invalid tag is rejected by Append.
func TestEvidenceTaggingRoundTrips(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer s.Close()

	m, err := s.Append(Event{Actor: "gm", Kind: KindOutcome, Evidence: EvidenceMeasured, Body: json.RawMessage(`{"x":1}`)})
	if err != nil {
		t.Fatalf("append measured: %v", err)
	}
	in, err := s.Append(Event{Actor: "red-1", Kind: KindMove, Evidence: EvidenceInferred, Body: json.RawMessage(`{"y":2}`)})
	if err != nil {
		t.Fatalf("append inferred: %v", err)
	}

	gotM, err := s.Get(m.Seq)
	if err != nil {
		t.Fatalf("Get measured: %v", err)
	}
	if gotM.Evidence != EvidenceMeasured {
		t.Errorf("measured round-trip = %q, want %q", gotM.Evidence, EvidenceMeasured)
	}
	gotIn, err := s.Get(in.Seq)
	if err != nil {
		t.Fatalf("Get inferred: %v", err)
	}
	if gotIn.Evidence != EvidenceInferred {
		t.Errorf("inferred round-trip = %q, want %q", gotIn.Evidence, EvidenceInferred)
	}

	// An invalid evidence tag is rejected without panicking.
	if _, err := s.Append(Event{Actor: "gm", Kind: KindMove, Evidence: Evidence("guessed")}); err == nil {
		t.Error("Append accepted invalid evidence tag, want error")
	}
}

func TestEvidenceValidAndString(t *testing.T) {
	if !EvidenceMeasured.Valid() || !EvidenceInferred.Valid() {
		t.Error("measured/inferred should be valid")
	}
	if Evidence("nope").Valid() {
		t.Error("unknown evidence should be invalid")
	}
	if EvidenceMeasured.String() != "measured" || EvidenceInferred.String() != "inferred" {
		t.Error("evidence String mismatch")
	}
	if KindMove.String() != "move" {
		t.Error("kind String mismatch")
	}
}

// tamper opens the on-disk SQLite file directly and runs an out-of-band update.
// The Store type intentionally provides no mutation API, so tests must reach
// around it to simulate corruption.
func tamper(t *testing.T, path, query string, arg any) {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("tamper open: %v", err)
	}
	defer raw.Close()
	if _, err := raw.Exec(query, arg); err != nil {
		t.Fatalf("tamper exec: %v", err)
	}
}
