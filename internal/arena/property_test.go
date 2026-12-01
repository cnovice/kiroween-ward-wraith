package arena

import (
	"testing"

	"pgregory.net/rapid"
)

// This file holds the property-based tests for the Arena engine's three core
// correctness properties, driven with pgregory.net/rapid:
//
//   - P1 Determinism (Req 1.3, 4.4)
//   - P2 Reachability (Req 3.1)
//   - P3 Fog integrity (Req 1.4)
//
// It only adds tests; it does not modify any arena source or the existing
// world_test.go / snapshot_test.go. All generators below produce *valid*
// worlds (symmetric adjacency referencing existing nodes, actors/vulns sited on
// existing nodes) so NewWorld never errors for a well-formed draw.

// worldSpec is a fully-described, valid world blueprint produced by the
// generator. Keeping the spec separate from the built *World lets P1 build two
// (or three) independent worlds from the identical blueprint and seed.
type worldSpec struct {
	seed   int64
	nodes  []Node
	actors []Actor
	vulns  map[NodeID]Vulnerability
}

// build constructs a fresh *World from the spec. Because the generator only
// yields valid blueprints, an error here is a generator bug and should fail the
// property rather than be silently skipped.
func (s worldSpec) build(rt *rapid.T) *World {
	w, err := NewWorld(s.seed, s.nodes, s.actors, s.vulns)
	if err != nil {
		rt.Fatalf("generator produced an invalid world: %v", err)
	}
	return w
}

// genWorldSpec draws a small, valid world: 3–8 nodes with symmetric adjacency,
// one node optionally marked the vault, a scattering of vulnerabilities, and
// 1–2 actors (teams are drawn freely so both red and blue appear across runs).
// Adjacency is built as an undirected edge set so every neighbor reference
// resolves and no node lists itself — exactly the validity NewWorld demands.
func genWorldSpec(rt *rapid.T) worldSpec {
	seed := rapid.Int64().Draw(rt, "seed")

	n := rapid.IntRange(3, 8).Draw(rt, "nodeCount")
	ids := make([]NodeID, n)
	for i := 0; i < n; i++ {
		ids[i] = NodeID(nodeName(i))
	}

	// Build an undirected edge set over distinct node pairs. For every pair we
	// flip a coin; adjacency is stored symmetrically so the map is always valid.
	adj := make(map[NodeID]map[NodeID]bool, n)
	for _, id := range ids {
		adj[id] = map[NodeID]bool{}
	}
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if rapid.Bool().Draw(rt, edgeLabel(i, j)) {
				adj[ids[i]][ids[j]] = true
				adj[ids[j]][ids[i]] = true
			}
		}
	}

	// Pick at most one vault node (-1 means "no vault this run").
	vaultIdx := rapid.IntRange(-1, n-1).Draw(rt, "vaultIndex")

	nodes := make([]Node, n)
	for i, id := range ids {
		neighbors := make([]NodeID, 0, len(adj[id]))
		// Walk ids in order for a deterministic neighbor slice (NewWorld sorts
		// anyway, but this keeps the generated spec stable under shrinking).
		for _, other := range ids {
			if adj[id][other] {
				neighbors = append(neighbors, other)
			}
		}
		nodes[i] = Node{
			ID:        id,
			Name:      "room-" + string(id),
			Neighbors: neighbors,
			IsVault:   i == vaultIdx,
		}
	}

	// Site vulnerabilities on a subset of existing nodes (iteration over ids is
	// ordered, so the draw labels stay stable).
	vulns := map[NodeID]Vulnerability{}
	for i, id := range ids {
		if rapid.Bool().Draw(rt, vulnLabel(i)) {
			vulns[id] = Vulnerability{
				ID:    "vuln-" + string(id),
				Class: "class-" + string(id),
			}
		}
	}

	// 1–2 actors, each on an existing node, each with a drawn team.
	actorCount := rapid.IntRange(1, 2).Draw(rt, "actorCount")
	actors := make([]Actor, actorCount)
	teams := []Team{TeamRed, TeamBlue}
	for i := 0; i < actorCount; i++ {
		posIdx := rapid.IntRange(0, n-1).Draw(rt, posLabel(i))
		team := teams[rapid.IntRange(0, len(teams)-1).Draw(rt, teamLabel(i))]
		actors[i] = Actor{
			ID:   AgentID(actorName(i)),
			Team: team,
			Pos:  ids[posIdx],
		}
	}

	return worldSpec{seed: seed, nodes: nodes, actors: actors, vulns: vulns}
}

// genMove draws a single, well-formed Move for one of the spec's actors. Targets
// are drawn from the full node set (and sometimes left empty) so both legal and
// illegal moves are exercised; Apply is responsible for rejecting the illegal
// ones without mutating state.
func genMove(rt *rapid.T, s worldSpec, label string) Move {
	actor := s.actors[rapid.IntRange(0, len(s.actors)-1).Draw(rt, label+"-actor")]
	mt := []MoveType{MoveLook, MoveMove, MoveProbe, MoveAct, MoveReport}[rapid.IntRange(0, 4).Draw(rt, label+"-type")]

	m := Move{Actor: actor.ID, Type: mt}

	// Draw a target node id (or empty) for the move types that use one.
	targets := make([]NodeID, 0, len(s.nodes)+1)
	targets = append(targets, "") // empty target exercises the "default to current" paths
	for _, n := range s.nodes {
		targets = append(targets, n.ID)
	}
	target := targets[rapid.IntRange(0, len(targets)-1).Draw(rt, label+"-target")]

	switch mt {
	case MoveMove, MoveProbe:
		m.Target = target
	case MoveAct:
		m.Kind = []ActKind{ActBreach, ActExfiltrate, ActTrap}[rapid.IntRange(0, 2).Draw(rt, label+"-kind")]
		m.Target = target
	case MoveReport:
		m.Text = rapid.String().Draw(rt, label+"-text")
	}
	return m
}

// genMoveSeq draws 0–12 moves for a spec.
func genMoveSeq(rt *rapid.T, s worldSpec) []Move {
	count := rapid.IntRange(0, 12).Draw(rt, "moveCount")
	moves := make([]Move, count)
	for i := 0; i < count; i++ {
		moves[i] = genMove(rt, s, moveLabel(i))
	}
	return moves
}

// --- Property P1: Determinism -------------------------------------------------

// TestP1Determinism asserts the engine's defining invariant: for any seed and
// any sequence of moves, applying that sequence to two (and a third) worlds
// built from the identical blueprint yields byte-identical Snapshot hashes and
// deeply-equal Snapshots. Nothing in Apply may read the wall clock or depend on
// Go's randomized map iteration, so repeated runs must never diverge.
//
// Validates: Requirement 1.3, 4.4 (P1 Determinism)
func TestP1Determinism(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		spec := genWorldSpec(rt)
		moves := genMoveSeq(rt, spec)

		run := func() (Snapshot, [32]byte) {
			w := spec.build(rt)
			for _, m := range moves {
				// Both accepted and rejected outcomes are fine; Apply never
				// panics and a rejection leaves the world unchanged.
				_, _ = w.Apply(m)
			}
			snap := w.Snapshot()
			return snap, snap.Hash()
		}

		s1, h1 := run()
		s2, h2 := run()
		s3, h3 := run()

		if h1 != h2 || h1 != h3 {
			rt.Fatalf("snapshot hashes diverged across identical runs: %x / %x / %x", h1, h2, h3)
		}
		if !snapshotEqual(s1, s2) || !snapshotEqual(s1, s3) {
			rt.Fatalf("snapshots diverged across identical runs:\n s1=%+v\n s2=%+v\n s3=%+v", s1, s2, s3)
		}
	})
}

// --- Property P2: Reachability ------------------------------------------------

// TestP2Reachability asserts movement never teleports: for any world and any
// single MoveMove drawn for a real actor, after Apply the actor is either on its
// original node or on an immediate neighbor of it — never a non-adjacent node.
// If the move was rejected, the actor must not have moved at all. Targets are
// drawn from the full node set so both the adjacent (accepted) and non-adjacent
// (rejected) branches are exercised.
//
// Validates: Requirement 3.1 (P2 Reachability)
func TestP2Reachability(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		spec := genWorldSpec(rt)
		w := spec.build(rt)

		actor := spec.actors[rapid.IntRange(0, len(spec.actors)-1).Draw(rt, "actor")]
		start, ok := w.ActorPos(actor.ID)
		if !ok {
			rt.Fatalf("generated actor %q missing from world", actor.ID)
		}

		// Allowed destinations = start node plus its neighbors, taken from the
		// ground-truth snapshot so the check does not rely on the move's own
		// claimed target.
		allowed := reachableFrom(w.Snapshot(), start)

		// Draw a target from the full node set (plus empty) so both adjacent and
		// non-adjacent destinations appear.
		targets := []NodeID{""}
		for _, n := range spec.nodes {
			targets = append(targets, n.ID)
		}
		target := targets[rapid.IntRange(0, len(targets)-1).Draw(rt, "target")]

		out, _ := w.Apply(Move{Actor: actor.ID, Type: MoveMove, Target: target})
		end, _ := w.ActorPos(actor.ID)

		if out.Accepted {
			if !allowed[end] {
				rt.Fatalf("accepted move left actor on non-adjacent node: start=%q end=%q target=%q allowed=%v",
					start, end, target, keys(allowed))
			}
		} else {
			if end != start {
				rt.Fatalf("rejected move still relocated actor: start=%q end=%q target=%q", start, end, target)
			}
		}
	})
}

// --- Property P3: Fog integrity -----------------------------------------------

// TestP3FogIntegrity asserts the two fog-of-war invariants after an arbitrary
// sequence of moves has revealed nodes and set traps:
//
//   - Blue's view contains ONLY nodes that are RevealedByBlue in the ground-truth
//     snapshot, and every actor Blue can see stands on a revealed node.
//   - Red's view never reports a trapped node, even for nodes that are actually
//     trapped in the snapshot.
//
// The resulting snapshot is the source of truth for what is revealed/trapped.
//
// Validates: Requirement 1.4 (P3 Fog integrity)
func TestP3FogIntegrity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		spec := genWorldSpec(rt)
		w := spec.build(rt)
		for _, m := range genMoveSeq(rt, spec) {
			_, _ = w.Apply(m)
		}

		snap := w.Snapshot()
		revealed := map[NodeID]bool{}
		trapped := map[NodeID]bool{}
		for _, n := range snap.Nodes {
			revealed[n.ID] = n.RevealedByBlue
			trapped[n.ID] = n.Trapped
		}

		// Blue: no unrevealed node may appear; no visible actor may stand on an
		// unrevealed node.
		blue := w.ViewFor(TeamBlue)
		for _, n := range blue.Nodes {
			if !revealed[n.ID] {
				rt.Fatalf("blue view leaked unrevealed node %q", n.ID)
			}
		}
		for _, a := range blue.Actors {
			if !revealed[a.Pos] {
				rt.Fatalf("blue sees actor %q on unrevealed node %q", a.ID, a.Pos)
			}
		}

		// Red: never sees a trap, regardless of the ground truth.
		red := w.ViewFor(TeamRed)
		for _, n := range red.Nodes {
			if n.Trapped {
				rt.Fatalf("red view exposed a trap at node %q (snapshot trapped=%v)", n.ID, trapped[n.ID])
			}
		}
	})
}

// --- helpers ------------------------------------------------------------------

// reachableFrom returns the set of nodes an actor on `start` may legally end on
// after a move: the start node itself plus each of its immediate neighbors.
func reachableFrom(s Snapshot, start NodeID) map[NodeID]bool {
	allowed := map[NodeID]bool{start: true}
	for _, n := range s.Nodes {
		if n.ID == start {
			for _, nb := range n.Neighbors {
				allowed[nb] = true
			}
		}
	}
	return allowed
}

// snapshotEqual reports whether two snapshots are observably identical. It is a
// field-by-field comparison so a divergence message can be precise, and so the
// test does not take a dependency on reflect semantics for slices.
func snapshotEqual(a, b Snapshot) bool {
	if a.Seed != b.Seed || len(a.Nodes) != len(b.Nodes) || len(a.Actors) != len(b.Actors) {
		return false
	}
	for i := range a.Nodes {
		na, nb := a.Nodes[i], b.Nodes[i]
		if na.ID != nb.ID || na.Name != nb.Name || na.IsVault != nb.IsVault ||
			na.RevealedByBlue != nb.RevealedByBlue || na.Breached != nb.Breached ||
			na.Trapped != nb.Trapped || na.VulnID != nb.VulnID ||
			na.VulnClass != nb.VulnClass || na.VulnExploited != nb.VulnExploited {
			return false
		}
		if len(na.Neighbors) != len(nb.Neighbors) {
			return false
		}
		for j := range na.Neighbors {
			if na.Neighbors[j] != nb.Neighbors[j] {
				return false
			}
		}
	}
	for i := range a.Actors {
		if a.Actors[i] != b.Actors[i] {
			return false
		}
	}
	return true
}

// keys returns the keys of a node-id set, for diagnostics only (the result is
// never used to drive assertions, so its iteration order cannot affect outcome).
func keys(m map[NodeID]bool) []NodeID {
	out := make([]NodeID, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// --- deterministic label/name helpers -----------------------------------------

func nodeName(i int) string     { return "n" + itoa(i) }
func actorName(i int) string    { return "a" + itoa(i) }
func edgeLabel(i, j int) string { return "edge-" + itoa(i) + "-" + itoa(j) }
func vulnLabel(i int) string    { return "vuln-" + itoa(i) }
func posLabel(i int) string     { return "pos-" + itoa(i) }
func teamLabel(i int) string    { return "team-" + itoa(i) }
func moveLabel(i int) string    { return "move-" + itoa(i) }

// itoa is a tiny non-negative int-to-string helper so label builders avoid
// pulling in strconv/fmt for trivial formatting.
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[pos:])
}
