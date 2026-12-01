package replay

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
)

// testFactory builds a small but non-trivial World: four nodes in a line
// (gate -> hall -> cellar -> vault), a Red attacker at the gate, a Blue
// defender in the hall, and an exploitable vulnerability on the vault. The seed
// is honored so the factory is a faithful stand-in for the real manor map.
func testFactory(seed int64) (*arena.World, error) {
	nodes := []arena.Node{
		{ID: "gate", Name: "front gate", Neighbors: []arena.NodeID{"hall"}},
		{ID: "hall", Name: "great hall", Neighbors: []arena.NodeID{"gate", "cellar"}},
		{ID: "cellar", Name: "cellar", Neighbors: []arena.NodeID{"hall", "vault"}},
		{ID: "vault", Name: "data vault", Neighbors: []arena.NodeID{"cellar"}, IsVault: true},
	}
	actors := []arena.Actor{
		{ID: "red-1", Team: arena.TeamRed, Pos: "gate"},
		{ID: "blue-1", Team: arena.TeamBlue, Pos: "hall"},
	}
	vulns := map[arena.NodeID]arena.Vulnerability{
		"vault": {ID: "weak-lock", Class: "physical"},
	}
	return arena.NewWorld(seed, nodes, actors, vulns)
}

// knownMoves is a fixed sequence exercising look, move, breach, trap and
// exfiltrate across both teams. It deliberately includes one move the arena
// rejects (blue-1 trying to breach) to confirm rejections replay identically.
func knownMoves() []arena.Move {
	return []arena.Move{
		{Actor: "blue-1", Type: arena.MoveLook},
		{Actor: "red-1", Type: arena.MoveMove, Target: "hall"},
		{Actor: "blue-1", Type: arena.MoveAct, Kind: arena.ActTrap}, // blue sets a trap in the hall
		{Actor: "red-1", Type: arena.MoveMove, Target: "cellar"},
		{Actor: "red-1", Type: arena.MoveMove, Target: "vault"},
		{Actor: "blue-1", Type: arena.MoveAct, Kind: arena.ActBreach, Target: "vault"}, // rejected: blue can't breach
		{Actor: "red-1", Type: arena.MoveAct, Kind: arena.ActBreach, Target: "vault"},
		{Actor: "red-1", Type: arena.MoveAct, Kind: arena.ActExfiltrate},
	}
}

// recordNight writes a complete single-night ledger into store: a NightStarted
// carrying the seed, one KindMove per move, and a NightEnded carrying the final
// state hash computed by actually running the moves on a fresh World. It returns
// the recorded hex hash so tests can assert replay recomputes the same value.
func recordNight(t *testing.T, store *ledger.Store, seed int64, moves []arena.Move) string {
	t.Helper()

	// Build the authoritative final state exactly as the GM would during a live
	// night, so the recorded hash is the true final-state hash.
	w, err := testFactory(seed)
	if err != nil {
		t.Fatalf("testFactory: %v", err)
	}

	nsBody, _ := json.Marshal(NightStartedBody{Seed: seed, Theme: "the-open-window"})
	if _, err := store.Append(ledger.Event{
		Night: 1, Turn: 0, Actor: "gm", Kind: ledger.KindNightStarted,
		Evidence: ledger.EvidenceMeasured, Body: nsBody,
	}); err != nil {
		t.Fatalf("append night_started: %v", err)
	}

	for i, m := range moves {
		// A rejection is expected for the illegal move; the arena leaves the
		// World unchanged, which is exactly what replay must reproduce.
		_, _ = w.Apply(m)
		mb, _ := json.Marshal(MoveBodyFromMove(m))
		if _, err := store.Append(ledger.Event{
			Night: 1, Turn: i + 1, Actor: string(m.Actor), Kind: ledger.KindMove,
			Evidence: ledger.EvidenceMeasured, Body: mb,
		}); err != nil {
			t.Fatalf("append move %d: %v", i, err)
		}
	}

	finalHash := StateHash(w)
	endBody, _ := json.Marshal(EndBody{StateHash: finalHash, Winner: "red"})
	if _, err := store.Append(ledger.Event{
		Night: 1, Turn: len(moves) + 1, Actor: "gm", Kind: ledger.KindNightEnded,
		Evidence: ledger.EvidenceMeasured, Body: endBody,
	}); err != nil {
		t.Fatalf("append night_ended: %v", err)
	}
	return finalHash
}

// TestReplayReproducesRecordedHash records a night, replays it, and asserts the
// recomputed final state hash equals the recorded one (Requirement 4.4).
func TestReplayReproducesRecordedHash(t *testing.T) {
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer store.Close()

	const seed = int64(1234)
	recorded := recordNight(t, store, seed, knownMoves())

	res, err := Replay(store, testFactory)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if !res.Match() {
		t.Fatalf("hash mismatch: recomputed %s, recorded %s", res.Recomputed, res.Recorded)
	}
	if res.Recomputed != recorded {
		t.Errorf("Recomputed = %s, want recorded %s", res.Recomputed, recorded)
	}
	if res.Recorded != recorded {
		t.Errorf("Recorded = %s, want %s", res.Recorded, recorded)
	}
	if res.Seed != seed {
		t.Errorf("Seed = %d, want %d", res.Seed, seed)
	}
	if res.MovesApplied != len(knownMoves()) {
		t.Errorf("MovesApplied = %d, want %d", res.MovesApplied, len(knownMoves()))
	}

	// The reconstructed final state must have the vault breached and exfiltrated
	// by Red, and a Blue trap in the hall — confirming the moves truly replayed.
	var vault, hall arena.NodeState
	for _, n := range res.Final.Nodes {
		switch n.ID {
		case "vault":
			vault = n
		case "hall":
			hall = n
		}
	}
	if !vault.Breached {
		t.Error("vault should be breached in replayed final state")
	}
	if !vault.VulnExploited {
		t.Error("vault vulnerability should be exploited in replayed final state")
	}
	if !hall.Trapped {
		t.Error("hall should be trapped in replayed final state")
	}
}

// TestReplayDeterministic replays the same ledger twice and asserts both runs
// produce the identical final hash (P1/P6 determinism, Req 4.4 / 1.3).
func TestReplayDeterministic(t *testing.T) {
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer store.Close()

	recordNight(t, store, 99, knownMoves())

	first, err := Replay(store, testFactory)
	if err != nil {
		t.Fatalf("first Replay: %v", err)
	}
	second, err := Replay(store, testFactory)
	if err != nil {
		t.Fatalf("second Replay: %v", err)
	}
	if first.Recomputed != second.Recomputed {
		t.Errorf("non-deterministic replay: %s != %s", first.Recomputed, second.Recomputed)
	}
}

// TestReplayTamperedLedgerFails writes a night to disk, flips a stored move
// body out-of-band, and confirms replay aborts. Because the ledger is
// hash-chained, Verify catches the tamper before any state is rebuilt.
func TestReplayTamperedLedgerFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.db")

	store, err := ledger.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	recordNight(t, store, 7, knownMoves())
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Sanity: the intact ledger replays cleanly.
	intact, err := ReplayFile(path, testFactory)
	if err != nil {
		t.Fatalf("intact ReplayFile: %v", err)
	}
	if !intact.Match() {
		t.Fatalf("intact ledger did not reproduce: %+v", intact)
	}

	// Tamper: flip a move body (seq=3 is the second recorded move) so the
	// recorded chain no longer matches its hashes.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("tamper open: %v", err)
	}
	newBody, _ := json.Marshal(MoveBody{Actor: "red-1", Type: string(arena.MoveMove), Target: "gate"})
	if _, err := raw.Exec(`UPDATE events SET body = ? WHERE seq = 3`, []byte(newBody)); err != nil {
		t.Fatalf("tamper exec: %v", err)
	}
	raw.Close()

	_, err = ReplayFile(path, testFactory)
	if err == nil {
		t.Fatal("replay of tampered ledger succeeded, want failure")
	}
	if !errors.Is(err, ErrBrokenChain) {
		t.Fatalf("tampered replay error = %v, want ErrBrokenChain", err)
	}
}

// TestReplayMismatchDetected builds a ledger whose recorded final hash is wrong
// (the recording lies about the end state) and confirms replay reports a
// mismatch rather than silently accepting it.
func TestReplayMismatchDetected(t *testing.T) {
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer store.Close()

	const seed = int64(55)
	nsBody, _ := json.Marshal(NightStartedBody{Seed: seed})
	if _, err := store.Append(ledger.Event{
		Night: 1, Actor: "gm", Kind: ledger.KindNightStarted,
		Evidence: ledger.EvidenceMeasured, Body: nsBody,
	}); err != nil {
		t.Fatalf("append night_started: %v", err)
	}
	move := arena.Move{Actor: "red-1", Type: arena.MoveMove, Target: "hall"}
	mb, _ := json.Marshal(MoveBodyFromMove(move))
	if _, err := store.Append(ledger.Event{
		Night: 1, Turn: 1, Actor: "red-1", Kind: ledger.KindMove,
		Evidence: ledger.EvidenceMeasured, Body: mb,
	}); err != nil {
		t.Fatalf("append move: %v", err)
	}
	// Record a deliberately wrong final hash.
	endBody, _ := json.Marshal(EndBody{StateHash: "deadbeef"})
	if _, err := store.Append(ledger.Event{
		Night: 1, Turn: 2, Actor: "gm", Kind: ledger.KindNightEnded,
		Evidence: ledger.EvidenceMeasured, Body: endBody,
	}); err != nil {
		t.Fatalf("append night_ended: %v", err)
	}

	res, err := Replay(store, testFactory)
	if !errors.Is(err, ErrMismatch) {
		t.Fatalf("Replay error = %v, want ErrMismatch", err)
	}
	if res.Match() {
		t.Error("Result.Match() = true on a mismatching ledger")
	}
	if res.Recorded != "deadbeef" {
		t.Errorf("Recorded = %q, want deadbeef", res.Recorded)
	}
}

// TestReplayNoNightStarted confirms a ledger with no NightStarted event is
// rejected (the seed is required to rebuild the World).
func TestReplayNoNightStarted(t *testing.T) {
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer store.Close()

	if _, err := store.Append(ledger.Event{
		Night: 1, Actor: "gm", Kind: ledger.KindOutcome,
		Evidence: ledger.EvidenceMeasured, Body: json.RawMessage(`{"winner":"blue"}`),
	}); err != nil {
		t.Fatalf("append: %v", err)
	}

	_, err = Replay(store, testFactory)
	if !errors.Is(err, ErrNoNightStarted) {
		t.Fatalf("Replay error = %v, want ErrNoNightStarted", err)
	}
}

// TestReplayNoRecordedHash confirms a ledger that records a night but no final
// state hash is reported as such (replay still returns the recomputed hash).
func TestReplayNoRecordedHash(t *testing.T) {
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer store.Close()

	nsBody, _ := json.Marshal(NightStartedBody{Seed: 3})
	if _, err := store.Append(ledger.Event{
		Night: 1, Actor: "gm", Kind: ledger.KindNightStarted,
		Evidence: ledger.EvidenceMeasured, Body: nsBody,
	}); err != nil {
		t.Fatalf("append night_started: %v", err)
	}

	res, err := Replay(store, testFactory)
	if !errors.Is(err, ErrNoRecordedHash) {
		t.Fatalf("Replay error = %v, want ErrNoRecordedHash", err)
	}
	if res.Recomputed == "" {
		t.Error("expected a recomputed hash even without a recorded one")
	}
}

// TestReplayNilFactory confirms a nil WorldFactory is rejected without panic.
func TestReplayNilFactory(t *testing.T) {
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer store.Close()

	if _, err := Replay(store, nil); err == nil {
		t.Fatal("Replay with nil factory succeeded, want error")
	}
}
