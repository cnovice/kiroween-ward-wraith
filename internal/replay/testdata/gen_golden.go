//go:build ignore

// Command gen_golden regenerates the golden replay fixture committed in this
// directory: golden-night.json. It records a FIXED Localhost Manor night (a
// fixed seed and a fixed, hand-written move sequence run against the real
// manor.NewWorld map) and writes the full event stream plus the authoritative
// final-state hash as diff-friendly JSON.
//
// The golden is JSON rather than a binary SQLite .db on purpose: the repo
// .gitignore ignores *.db, and JSON stays tracked without fighting that rule
// and reviews cleanly in a diff.
//
// Regenerate (only when an intentional engine change should move the golden):
//
//	go run ./internal/replay/testdata/gen_golden.go
//
// Then eyeball the diff and run the golden test to confirm it still verifies
// and replays:
//
//	go test ./internal/replay/ -run Golden -count=2
//
// This file is build-tagged `ignore`, so it never compiles into the replay
// package or its tests; it exists only to be `go run`.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/replay"
)

// goldenSeed and goldenMoves define the fixed night. Keep them in sync with the
// documentation in golden_test.go.
const goldenSeed = int64(20261031) // Kiroween: 2026-10-31

// goldenMoves is a fixed script: the Red wraith descends from the porch toward
// the vault, breaches the secret passage's debug endpoint, reaches the vault
// and exfiltrates (the Red win condition); the Blue hunter explores and traps.
// It includes at least one move the arena rejects to prove rejections replay
// identically.
func goldenMoves() []arena.Move {
	return []arena.Move{
		{Actor: manor.AgentBlueHunter, Type: arena.MoveLook},
		{Actor: manor.AgentBlueHunter, Type: arena.MoveAct, Kind: arena.ActTrap},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeLobby},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeKitchen},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeBoilerRoom},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeSecretPassage},
		{Actor: manor.AgentRedWraith, Type: arena.MoveAct, Kind: arena.ActBreach, Target: manor.NodeSecretPassage},
		// Rejected: Blue cannot breach. Must replay as a no-op.
		{Actor: manor.AgentBlueHunter, Type: arena.MoveAct, Kind: arena.ActBreach, Target: manor.NodeServerRoom},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeVault},
		{Actor: manor.AgentRedWraith, Type: arena.MoveAct, Kind: arena.ActExfiltrate},
	}
}

// goldenEvent is the portable JSON shape of one ledger event in the fixture.
// It mirrors the fields replay reads; prev_hash/hash are intentionally omitted
// because the loader re-appends through ledger.Append, which recomputes the
// hash chain from scratch.
type goldenEvent struct {
	Night    int             `json:"night"`
	Turn     int             `json:"turn"`
	Actor    string          `json:"actor"`
	Kind     string          `json:"kind"`
	Body     json.RawMessage `json:"body"`
	Evidence string          `json:"evidence"`
}

// goldenFile is the top-level fixture: metadata, the expected final-state hash,
// and the ordered event stream.
type goldenFile struct {
	Seed         int64         `json:"seed"`
	Theme        string        `json:"theme"`
	ExpectedHash string        `json:"expected_hash"`
	Events       []goldenEvent `json:"events"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gen_golden:", err)
		os.Exit(1)
	}
}

func run() error {
	// Record into an in-memory ledger, then dump its events to JSON.
	store, err := ledger.OpenMemory()
	if err != nil {
		return err
	}
	defer store.Close()

	w, err := manor.NewWorld(goldenSeed)
	if err != nil {
		return err
	}

	const theme = "the-open-window"
	moves := goldenMoves()

	nsBody, _ := json.Marshal(replay.NightStartedBody{Seed: goldenSeed, Theme: theme})
	if _, err := store.Append(ledger.Event{
		Night: 1, Turn: 0, Actor: "gm", Kind: ledger.KindNightStarted,
		Evidence: ledger.EvidenceMeasured, Body: nsBody,
	}); err != nil {
		return err
	}
	for i, m := range moves {
		_, _ = w.Apply(m)
		mb, _ := json.Marshal(replay.MoveBodyFromMove(m))
		if _, err := store.Append(ledger.Event{
			Night: 1, Turn: i + 1, Actor: string(m.Actor), Kind: ledger.KindMove,
			Evidence: ledger.EvidenceMeasured, Body: mb,
		}); err != nil {
			return err
		}
	}
	finalHash := replay.StateHash(w)
	endBody, _ := json.Marshal(replay.EndBody{StateHash: finalHash, Winner: "red"})
	if _, err := store.Append(ledger.Event{
		Night: 1, Turn: len(moves) + 1, Actor: "gm", Kind: ledger.KindNightEnded,
		Evidence: ledger.EvidenceMeasured, Body: endBody,
	}); err != nil {
		return err
	}

	if err := store.Verify(); err != nil {
		return fmt.Errorf("recorded ledger does not verify: %w", err)
	}

	events, err := store.All()
	if err != nil {
		return err
	}
	out := goldenFile{Seed: goldenSeed, Theme: theme, ExpectedHash: finalHash}
	for _, e := range events {
		out.Events = append(out.Events, goldenEvent{
			Night: e.Night, Turn: e.Turn, Actor: e.Actor, Kind: string(e.Kind),
			Body: e.Body, Evidence: string(e.Evidence),
		})
	}

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	// Write next to this source file.
	_, self, _, _ := runtime.Caller(0)
	dst := filepath.Join(filepath.Dir(self), "golden-night.json")
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s (hash %s, %d events)\n", dst, finalHash, len(out.Events))
	return nil
}
