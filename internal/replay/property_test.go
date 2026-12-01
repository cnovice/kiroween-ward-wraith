package replay

import (
	"encoding/json"
	"errors"
	"testing"

	"pgregory.net/rapid"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
)

// Validates: Requirement 4.4 (P6 Replay)
//
// P6 — "For any recorded night, replaying its ledger reproduces the final state
// hash." This file is the property-based form of that claim, drawing many
// random-but-valid worlds and move sequences, recording each as a ledger, and
// asserting replay recomputes exactly the hash the recording closed with.

// genWorld is a random valid small World plus a deterministic factory that
// rebuilds it from a seed. The factory is what Replay calls to reconstruct the
// night's initial World, so it must reproduce the same static map (nodes,
// edges, vulnerabilities, actors) for a given seed — only the mutable state
// (revealed/breached/trapped) is left to the replayed moves.
type genWorld struct {
	seed    int64
	nodeIDs []arena.NodeID
	actors  []arena.Actor
	factory WorldFactory
}

// drawWorld generates a small, structurally valid World: a connected line of
// nodes (so adjacency is symmetric and every room is reachable), one Red and
// one Blue actor placed on existing nodes, the last node flagged as the vault,
// and an exploitable vulnerability sited on a random existing node. Generators
// only ever produce valid input; construction errors cause an rt.Skip rather
// than a failure, because P6 is a claim about *recordable* nights, not about
// rejecting malformed maps (that is the arena's own contract, tested elsewhere).
func drawWorld(rt *rapid.T) genWorld {
	n := rapid.IntRange(2, 6).Draw(rt, "nodeCount")
	seed := rapid.Int64().Draw(rt, "seed")

	// A line graph: node_i neighbours node_{i-1} and node_{i+1}. Symmetric by
	// construction, so NewWorld's validation always passes.
	nodeIDs := make([]arena.NodeID, n)
	for i := 0; i < n; i++ {
		nodeIDs[i] = arena.NodeID(nodeName(i))
	}
	nodes := make([]arena.Node, n)
	for i := 0; i < n; i++ {
		var nbrs []arena.NodeID
		if i > 0 {
			nbrs = append(nbrs, nodeIDs[i-1])
		}
		if i < n-1 {
			nbrs = append(nbrs, nodeIDs[i+1])
		}
		nodes[i] = arena.Node{
			ID:        nodeIDs[i],
			Name:      "room-" + string(nodeIDs[i]),
			Neighbors: nbrs,
			IsVault:   i == n-1, // the far end is the vault
		}
	}

	// Site one vulnerability on a random existing node so breach is reachable
	// in at least some runs.
	vulnNode := nodeIDs[rapid.IntRange(0, n-1).Draw(rt, "vulnNode")]
	vulns := map[arena.NodeID]arena.Vulnerability{
		vulnNode: {ID: "weak-spot", Class: "physical"},
	}

	// One Red and one Blue actor, each on a random existing node.
	redPos := nodeIDs[rapid.IntRange(0, n-1).Draw(rt, "redPos")]
	bluePos := nodeIDs[rapid.IntRange(0, n-1).Draw(rt, "bluePos")]
	actors := []arena.Actor{
		{ID: "red-1", Team: arena.TeamRed, Pos: redPos},
		{ID: "blue-1", Team: arena.TeamBlue, Pos: bluePos},
	}

	// The factory rebuilds the identical static map for the seed. NewWorld
	// deep-copies its inputs, but we hand it fresh copies each call anyway so a
	// prior Replay's mutations can never leak into a later rebuild.
	factory := func(s int64) (*arena.World, error) {
		fnodes := make([]arena.Node, len(nodes))
		for i := range nodes {
			fnodes[i] = arena.Node{
				ID:        nodes[i].ID,
				Name:      nodes[i].Name,
				Neighbors: append([]arena.NodeID(nil), nodes[i].Neighbors...),
				IsVault:   nodes[i].IsVault,
			}
		}
		fvulns := make(map[arena.NodeID]arena.Vulnerability, len(vulns))
		for k, v := range vulns {
			fvulns[k] = v
		}
		factors := append([]arena.Actor(nil), actors...)
		return arena.NewWorld(s, fnodes, factors, fvulns)
	}

	return genWorld{seed: seed, nodeIDs: nodeIDs, actors: actors, factory: factory}
}

// nodeName gives a stable, sortable node id for index i.
func nodeName(i int) string {
	const letters = "abcdefghij"
	return string(letters[i%len(letters)]) + "-node"
}

// drawMoves generates a short random sequence of moves over the generated
// world's actors and nodes. Moves may be illegal (e.g. a Blue breach, a move to
// a non-adjacent node); that is intentional — the arena rejects them and leaves
// the World unchanged, and replay must reproduce that identically. Keeping the
// sequence short keeps each property example fast.
func drawMoves(rt *rapid.T, gw genWorld) []arena.Move {
	count := rapid.IntRange(0, 10).Draw(rt, "moveCount")
	actorIDs := []arena.AgentID{gw.actors[0].ID, gw.actors[1].ID}
	moveTypes := []arena.MoveType{
		arena.MoveLook, arena.MoveMove, arena.MoveProbe, arena.MoveAct, arena.MoveReport,
	}
	actKinds := []arena.ActKind{
		arena.ActBreach, arena.ActExfiltrate, arena.ActTrap, arena.ActNone,
	}

	moves := make([]arena.Move, count)
	for i := 0; i < count; i++ {
		actor := actorIDs[rapid.IntRange(0, len(actorIDs)-1).Draw(rt, "actor")]
		mt := moveTypes[rapid.IntRange(0, len(moveTypes)-1).Draw(rt, "moveType")]
		target := gw.nodeIDs[rapid.IntRange(0, len(gw.nodeIDs)-1).Draw(rt, "target")]
		kind := actKinds[rapid.IntRange(0, len(actKinds)-1).Draw(rt, "actKind")]
		moves[i] = arena.Move{Actor: actor, Type: mt, Target: target, Kind: kind}
	}
	return moves
}

// recordGenNight records a generated night into store: a NightStarted carrying
// the seed, one KindMove per move, and a NightEnded carrying the authoritative
// final-state hash computed by actually running the moves on a fresh World. It
// returns that recorded hash. It mirrors how the GM records a live night, so the
// ledger is a faithful subject for replay.
func recordGenNight(rt *rapid.T, store *ledger.Store, gw genWorld, moves []arena.Move) (string, bool) {
	w, err := gw.factory(gw.seed)
	if err != nil {
		return "", false
	}

	nsBody, _ := json.Marshal(NightStartedBody{Seed: gw.seed, Theme: "property-night"})
	if _, err := store.Append(ledger.Event{
		Night: 1, Turn: 0, Actor: "gm", Kind: ledger.KindNightStarted,
		Evidence: ledger.EvidenceMeasured, Body: nsBody,
	}); err != nil {
		rt.Fatalf("append night_started: %v", err)
	}

	for i, m := range moves {
		// Apply to the authoritative world; a rejection is fine — the arena
		// leaves the World unchanged and replay reproduces that.
		_, _ = w.Apply(m)
		mb, _ := json.Marshal(MoveBodyFromMove(m))
		if _, err := store.Append(ledger.Event{
			Night: 1, Turn: i + 1, Actor: string(m.Actor), Kind: ledger.KindMove,
			Evidence: ledger.EvidenceMeasured, Body: mb,
		}); err != nil {
			rt.Fatalf("append move %d: %v", i, err)
		}
	}

	finalHash := StateHash(w)
	endBody, _ := json.Marshal(EndBody{StateHash: finalHash, Winner: "red"})
	if _, err := store.Append(ledger.Event{
		Night: 1, Turn: len(moves) + 1, Actor: "gm", Kind: ledger.KindNightEnded,
		Evidence: ledger.EvidenceMeasured, Body: endBody,
	}); err != nil {
		rt.Fatalf("append night_ended: %v", err)
	}
	return finalHash, true
}

// TestReplayReproducesHashProperty is P6 in property form: for any recorded
// night (random valid world + random short move sequence), replaying its ledger
// reproduces the recorded final state hash, and a second replay yields the same
// hash (replay is deterministic).
//
// Validates: Requirement 4.4 (P6 Replay)
func TestReplayReproducesHashProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		gw := drawWorld(rt)

		// Skip (not fail) if the generated world cannot be constructed; the
		// generators aim to only produce valid worlds, so this is a guard, not
		// an expected path. P6 concerns recordable nights.
		if _, err := gw.factory(gw.seed); err != nil {
			rt.Skipf("unconstructable world: %v", err)
		}

		moves := drawMoves(rt, gw)

		store, err := ledger.OpenMemory()
		if err != nil {
			rt.Fatalf("OpenMemory: %v", err)
		}
		defer store.Close()

		recorded, ok := recordGenNight(rt, store, gw, moves)
		if !ok {
			rt.Skip("could not record night")
		}

		res, err := Replay(store, gw.factory)
		if err != nil {
			rt.Fatalf("Replay: %v", err)
		}
		if !res.Match() {
			rt.Fatalf("hash mismatch: recomputed %s, recorded %s", res.Recomputed, res.Recorded)
		}
		if res.Recomputed != recorded {
			rt.Fatalf("Recomputed %s != recorded %s", res.Recomputed, recorded)
		}
		if res.MovesApplied != len(moves) {
			rt.Fatalf("MovesApplied = %d, want %d", res.MovesApplied, len(moves))
		}

		// Replay a second time: determinism of replay itself.
		res2, err := Replay(store, gw.factory)
		if err != nil {
			rt.Fatalf("second Replay: %v", err)
		}
		if res2.Recomputed != res.Recomputed {
			rt.Fatalf("non-deterministic replay: %s != %s", res2.Recomputed, res.Recomputed)
		}
	})
}

// TestReplayPropertyMismatchIsNotTrivial guards against a trivially-true P6: if
// the recorded hash were ignored, Match() would still report success. Here we
// deliberately record a wrong final hash and confirm Replay reports a mismatch,
// so the property above is meaningfully checking the recorded value. This is a
// single targeted case rather than a drawn property.
func TestReplayPropertyMismatchIsNotTrivial(t *testing.T) {
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer store.Close()

	nsBody, _ := json.Marshal(NightStartedBody{Seed: 1})
	if _, err := store.Append(ledger.Event{
		Night: 1, Actor: "gm", Kind: ledger.KindNightStarted,
		Evidence: ledger.EvidenceMeasured, Body: nsBody,
	}); err != nil {
		t.Fatalf("append night_started: %v", err)
	}
	endBody, _ := json.Marshal(EndBody{StateHash: "deadbeef"})
	if _, err := store.Append(ledger.Event{
		Night: 1, Turn: 1, Actor: "gm", Kind: ledger.KindNightEnded,
		Evidence: ledger.EvidenceMeasured, Body: endBody,
	}); err != nil {
		t.Fatalf("append night_ended: %v", err)
	}

	res, err := Replay(store, testFactory)
	if !errors.Is(err, ErrMismatch) {
		t.Fatalf("Replay error = %v, want ErrMismatch", err)
	}
	if res.Match() {
		t.Error("Result.Match() = true on a deliberately wrong recorded hash")
	}
}
