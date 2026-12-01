package replay_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/replay"
)

// This is the golden-replay test the steering requires: a recorded Localhost
// Manor night is checked into testdata/golden-night.json and must replay to the
// identical final Arena state every run (Requirement 4.4, steering
// "golden-replay tests").
//
// The fixture is a portable JSON dump (not a binary SQLite .db) on purpose: the
// repo .gitignore ignores *.db, so a JSON golden stays tracked without a
// negate rule and reviews cleanly in a diff. The loader below re-appends the
// events into a fresh ledger, which recomputes the hash chain, so the fixture
// need not carry hashes — the golden must still Verify after loading.
//
// Regenerate the fixture only when an intentional engine change should move it:
//
//	go run ./internal/replay/testdata/gen_golden.go
//
// (see internal/replay/testdata/gen_golden.go). This test lives in package
// replay_test and imports manor; manor imports only arena, so there is no
// import cycle.

// goldenEvent mirrors the JSON shape written by gen_golden.go. prev_hash/hash
// are deliberately absent: ledger.Append recomputes them on load.
type goldenEvent struct {
	Night    int             `json:"night"`
	Turn     int             `json:"turn"`
	Actor    string          `json:"actor"`
	Kind     string          `json:"kind"`
	Body     json.RawMessage `json:"body"`
	Evidence string          `json:"evidence"`
}

type goldenFile struct {
	Seed         int64         `json:"seed"`
	Theme        string        `json:"theme"`
	ExpectedHash string        `json:"expected_hash"`
	Events       []goldenEvent `json:"events"`
}

// loadGolden reads and decodes the committed fixture.
func loadGolden(t *testing.T) goldenFile {
	t.Helper()
	path := filepath.Join("testdata", "golden-night.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden fixture: %v", err)
	}
	var gf goldenFile
	if err := json.Unmarshal(data, &gf); err != nil {
		t.Fatalf("decode golden fixture: %v", err)
	}
	if len(gf.Events) == 0 {
		t.Fatal("golden fixture has no events")
	}
	if gf.ExpectedHash == "" {
		t.Fatal("golden fixture has no expected_hash")
	}
	return gf
}

// loadIntoLedger appends every fixture event into a fresh in-memory ledger,
// rebuilding the hash chain from scratch.
func loadIntoLedger(t *testing.T, gf goldenFile) *ledger.Store {
	t.Helper()
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	for i, ge := range gf.Events {
		if _, err := store.Append(ledger.Event{
			Night:    ge.Night,
			Turn:     ge.Turn,
			Actor:    ge.Actor,
			Kind:     ledger.EventKind(ge.Kind),
			Body:     ge.Body,
			Evidence: ledger.Evidence(ge.Evidence),
		}); err != nil {
			store.Close()
			t.Fatalf("append golden event %d (%s): %v", i, ge.Kind, err)
		}
	}
	return store
}

// TestGoldenReplayReproducesFinalState loads the committed golden ledger,
// replays it against the real Localhost Manor factory, and asserts the
// recomputed final-state hash equals the committed expected hash. The golden is
// a real manor night, so this is the end-to-end "recorded ledger replays to the
// identical final Arena state" guarantee (Req 4.4).
func TestGoldenReplayReproducesFinalState(t *testing.T) {
	gf := loadGolden(t)
	store := loadIntoLedger(t, gf)
	defer store.Close()

	// A golden that does not Verify is worthless: assert the loaded chain is
	// intact before trusting its replay.
	if err := store.Verify(); err != nil {
		t.Fatalf("golden ledger failed chain verification: %v", err)
	}

	res, err := replay.Replay(store, manor.NewWorld)
	if err != nil {
		t.Fatalf("replay golden: %v", err)
	}
	if !res.Match() {
		t.Fatalf("golden hash mismatch: recomputed %s, recorded %s", res.Recomputed, res.Recorded)
	}
	if res.Recomputed != gf.ExpectedHash {
		t.Errorf("recomputed %s != committed expected_hash %s", res.Recomputed, gf.ExpectedHash)
	}
	if res.Recorded != gf.ExpectedHash {
		t.Errorf("ledger-recorded hash %s != committed expected_hash %s", res.Recorded, gf.ExpectedHash)
	}
	if res.Seed != gf.Seed {
		t.Errorf("replay seed %d != fixture seed %d", res.Seed, gf.Seed)
	}
}

// TestGoldenReplayStable replays the golden twice and asserts both runs produce
// the identical final hash — the golden must be stable run-to-run (Req 4.4).
func TestGoldenReplayStable(t *testing.T) {
	gf := loadGolden(t)

	first := replayGolden(t, gf)
	second := replayGolden(t, gf)
	if first != second {
		t.Fatalf("golden replay not stable: %s != %s", first, second)
	}
	if first != gf.ExpectedHash {
		t.Errorf("golden replay %s != expected %s", first, gf.ExpectedHash)
	}
}

// replayGolden loads the fixture into a fresh ledger and returns the recomputed
// final-state hash.
func replayGolden(t *testing.T, gf goldenFile) string {
	t.Helper()
	store := loadIntoLedger(t, gf)
	defer store.Close()
	res, err := replay.Replay(store, manor.NewWorld)
	if err != nil {
		t.Fatalf("replay golden: %v", err)
	}
	return res.Recomputed
}
