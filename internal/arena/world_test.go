package arena

import (
	"errors"
	"reflect"
	"testing"
)

// buildFixture returns a small but representative manor for mechanics tests:
//
//	porch ── hall ── vault
//	           │
//	         annex (has an exploitable vulnerability)
//
// A Red actor starts on the porch, a Blue actor in the hall.
func buildFixture(t *testing.T, seed int64) *World {
	t.Helper()
	nodes := []Node{
		{ID: "porch", Name: "front porch", Neighbors: []NodeID{"hall"}},
		{ID: "hall", Name: "grand hall", Neighbors: []NodeID{"porch", "vault", "annex"}},
		{ID: "vault", Name: "customer vault", Neighbors: []NodeID{"hall"}, IsVault: true},
		{ID: "annex", Name: "forgotten annex", Neighbors: []NodeID{"hall"}},
	}
	actors := []Actor{
		{ID: "red-1", Team: TeamRed, Pos: "porch"},
		{ID: "blue-1", Team: TeamBlue, Pos: "hall"},
	}
	vulns := map[NodeID]Vulnerability{
		"annex": {ID: "abandoned-legacy-service", Class: "annex"},
		"vault": {ID: "vault-data", Class: "vault"},
	}
	w, err := NewWorld(seed, nodes, actors, vulns)
	if err != nil {
		t.Fatalf("NewWorld: %v", err)
	}
	return w
}

func TestNewWorldValidatesMap(t *testing.T) {
	// Dangling neighbor reference.
	_, err := NewWorld(1, []Node{{ID: "a", Neighbors: []NodeID{"ghost"}}}, nil, nil)
	if !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("want ErrUnknownNode for dangling neighbor, got %v", err)
	}
	// Actor on a missing node.
	_, err = NewWorld(1, []Node{{ID: "a"}}, []Actor{{ID: "x", Team: TeamRed, Pos: "nowhere"}}, nil)
	if !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("want ErrUnknownNode for misplaced actor, got %v", err)
	}
	// Duplicate node id.
	_, err = NewWorld(1, []Node{{ID: "a"}, {ID: "a"}}, nil, nil)
	if !errors.Is(err, ErrIllegalMove) {
		t.Fatalf("want ErrIllegalMove for duplicate node, got %v", err)
	}
}

func TestApplyAcceptsLegalMove(t *testing.T) {
	w := buildFixture(t, 1)
	out, err := w.Apply(Move{Actor: "red-1", Type: MoveMove, Target: "hall"})
	if err != nil {
		t.Fatalf("legal move errored: %v", err)
	}
	if !out.Accepted || out.Reason != "ok" {
		t.Fatalf("legal move not accepted: %+v", out)
	}
	if pos, _ := w.ActorPos("red-1"); pos != "hall" {
		t.Fatalf("actor did not move, pos=%q", pos)
	}
}

func TestApplyAllowsStayingInPlace(t *testing.T) {
	// Req 3.1: a move action can move to an adjacent node OR keep it in place.
	w := buildFixture(t, 1)
	out, err := w.Apply(Move{Actor: "red-1", Type: MoveMove, Target: "porch"})
	if err != nil || !out.Accepted {
		t.Fatalf("staying in place should be legal: out=%+v err=%v", out, err)
	}
	if pos, _ := w.ActorPos("red-1"); pos != "porch" {
		t.Fatalf("actor should remain on porch, pos=%q", pos)
	}
}

func TestApplyRejectsOutOfRangeMoveWithoutPanic(t *testing.T) {
	w := buildFixture(t, 1)
	before := w.Snapshot()

	// porch is only adjacent to hall; moving straight to vault must be rejected.
	out, err := w.Apply(Move{Actor: "red-1", Type: MoveMove, Target: "vault"})
	if out.Accepted {
		t.Fatalf("out-of-range move should be rejected: %+v", out)
	}
	if !errors.Is(err, ErrNotAdjacent) {
		t.Fatalf("want ErrNotAdjacent, got %v", err)
	}
	if out.Reason != "not-adjacent" {
		t.Fatalf("want reason not-adjacent, got %q", out.Reason)
	}
	// World must be unchanged after a rejection.
	if !reflect.DeepEqual(before, w.Snapshot()) {
		t.Fatalf("rejected move mutated the world")
	}
}

func TestApplyRejectsUnknownActorAndNode(t *testing.T) {
	w := buildFixture(t, 1)

	out, err := w.Apply(Move{Actor: "ghost", Type: MoveLook})
	if out.Accepted || !errors.Is(err, ErrUnknownActor) {
		t.Fatalf("unknown actor: out=%+v err=%v", out, err)
	}

	out, err = w.Apply(Move{Actor: "red-1", Type: MoveMove, Target: "nowhere"})
	if out.Accepted || !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("unknown node: out=%+v err=%v", out, err)
	}
}

func TestApplyRejectsUnknownMoveAndActKind(t *testing.T) {
	w := buildFixture(t, 1)

	out, err := w.Apply(Move{Actor: "red-1", Type: MoveType("teleport")})
	if out.Accepted || !errors.Is(err, ErrIllegalMove) {
		t.Fatalf("unknown move type should be illegal: out=%+v err=%v", out, err)
	}

	out, err = w.Apply(Move{Actor: "red-1", Type: MoveAct, Kind: ActNone})
	if out.Accepted || !errors.Is(err, ErrIllegalMove) {
		t.Fatalf("act without kind should be illegal: out=%+v err=%v", out, err)
	}
}

func TestBreachAndExfiltrate(t *testing.T) {
	w := buildFixture(t, 1)

	// Red must be adjacent to breach: from porch, annex is not adjacent.
	out, err := w.Apply(Move{Actor: "red-1", Type: MoveAct, Kind: ActBreach, Target: "annex"})
	if out.Accepted || !errors.Is(err, ErrNotAdjacent) {
		t.Fatalf("breach from non-adjacent node should fail: out=%+v err=%v", out, err)
	}

	// Walk red into the hall, then breach the adjacent annex.
	if _, err := w.Apply(Move{Actor: "red-1", Type: MoveMove, Target: "hall"}); err != nil {
		t.Fatalf("move to hall: %v", err)
	}
	out, err = w.Apply(Move{Actor: "red-1", Type: MoveAct, Kind: ActBreach, Target: "annex"})
	if err != nil || !out.Accepted {
		t.Fatalf("breach of annex should succeed: out=%+v err=%v", out, err)
	}

	// Breaching an already-exploited vuln fails.
	out, _ = w.Apply(Move{Actor: "red-1", Type: MoveAct, Kind: ActBreach, Target: "annex"})
	if out.Accepted {
		t.Fatalf("re-breaching an exploited node should fail")
	}

	// Move to the vault and exfiltrate -> Red win condition.
	if _, err := w.Apply(Move{Actor: "red-1", Type: MoveMove, Target: "vault"}); err != nil {
		t.Fatalf("move to vault: %v", err)
	}
	out, err = w.Apply(Move{Actor: "red-1", Type: MoveAct, Kind: ActExfiltrate})
	if err != nil || !out.Accepted || !out.VaultBreached {
		t.Fatalf("exfiltrate on vault should win: out=%+v err=%v", out, err)
	}
}

func TestBlueCannotBreachRedCannotTrap(t *testing.T) {
	w := buildFixture(t, 1)

	// Blue in the hall tries to breach the adjacent annex: defenders cannot breach.
	out, _ := w.Apply(Move{Actor: "blue-1", Type: MoveAct, Kind: ActBreach, Target: "annex"})
	if out.Accepted {
		t.Fatalf("blue should not be able to breach")
	}

	// Red tries to set a trap: attackers cannot trap.
	out, _ = w.Apply(Move{Actor: "red-1", Type: MoveAct, Kind: ActTrap})
	if out.Accepted {
		t.Fatalf("red should not be able to set traps")
	}
}

func TestViewForHidesUnexploredNodesFromBlue(t *testing.T) {
	w := buildFixture(t, 1)

	// Fresh Blue has revealed nothing, so its view has no nodes.
	v := w.ViewFor(TeamBlue)
	if len(v.Nodes) != 0 {
		t.Fatalf("blue should see no nodes before exploring, got %d", len(v.Nodes))
	}

	// Blue looks from the hall: reveals hall + its neighbors (porch, vault, annex).
	if _, err := w.Apply(Move{Actor: "blue-1", Type: MoveLook}); err != nil {
		t.Fatalf("look: %v", err)
	}
	v = w.ViewFor(TeamBlue)
	revealed := map[NodeID]bool{}
	for _, n := range v.Nodes {
		revealed[n.ID] = true
	}
	for _, want := range []NodeID{"hall", "porch", "vault", "annex"} {
		if !revealed[want] {
			t.Fatalf("blue should see %q after looking from the hall", want)
		}
	}

	// Nodes must be ordered by NodeID for deterministic rendering.
	for i := 1; i < len(v.Nodes); i++ {
		if v.Nodes[i-1].ID > v.Nodes[i].ID {
			t.Fatalf("blue view nodes not sorted by id: %v", v.Nodes)
		}
	}
}

func TestViewForHidesTrapsFromRed(t *testing.T) {
	w := buildFixture(t, 1)

	// Blue sets a trap in the hall.
	if _, err := w.Apply(Move{Actor: "blue-1", Type: MoveAct, Kind: ActTrap}); err != nil {
		t.Fatalf("trap: %v", err)
	}

	// Red sees every node but never a trap flag.
	red := w.ViewFor(TeamRed)
	for _, n := range red.Nodes {
		if n.Trapped {
			t.Fatalf("red must never see traps, node %q was trapped in view", n.ID)
		}
	}

	// Neutral (and Blue) do see the trap, confirming it exists in the world.
	neutral := w.ViewFor(TeamNeutral)
	var sawTrap bool
	for _, n := range neutral.Nodes {
		if n.ID == "hall" && n.Trapped {
			sawTrap = true
		}
	}
	if !sawTrap {
		t.Fatalf("neutral view should show the hall trap")
	}
}

func TestDeterminismSameSeedSameMoves(t *testing.T) {
	// Req 1.3: same seed + same move list => identical final state.
	moves := []Move{
		{Actor: "blue-1", Type: MoveLook},
		{Actor: "red-1", Type: MoveMove, Target: "hall"},
		{Actor: "blue-1", Type: MoveAct, Kind: ActTrap},
		{Actor: "red-1", Type: MoveAct, Kind: ActBreach, Target: "annex"},
		{Actor: "red-1", Type: MoveMove, Target: "vault"},
		{Actor: "blue-1", Type: MoveMove, Target: "annex"},
		{Actor: "red-1", Type: MoveAct, Kind: ActExfiltrate},
	}

	run := func() Snapshot {
		w := buildFixture(t, 42)
		for _, m := range moves {
			if _, err := w.Apply(m); err != nil {
				t.Fatalf("move %+v failed: %v", m, err)
			}
		}
		return w.Snapshot()
	}

	a, b := run(), run()
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("same seed + same moves produced different state:\n a=%+v\n b=%+v", a, b)
	}
}

func TestRejectedMovesLeaveStateUnchanged(t *testing.T) {
	w := buildFixture(t, 7)
	before := w.Snapshot()

	illegal := []Move{
		{Actor: "ghost", Type: MoveLook},
		{Actor: "red-1", Type: MoveMove, Target: "vault"},                  // not adjacent
		{Actor: "red-1", Type: MoveAct, Kind: ActExfiltrate},               // not on vault
		{Actor: "blue-1", Type: MoveAct, Kind: ActBreach, Target: "annex"}, // blue can't breach
		{Actor: "red-1", Type: MoveType("bogus")},
	}
	for _, m := range illegal {
		if out, err := w.Apply(m); out.Accepted || err == nil {
			t.Fatalf("expected rejection for %+v, got out=%+v err=%v", m, out, err)
		}
	}
	if !reflect.DeepEqual(before, w.Snapshot()) {
		t.Fatalf("a rejected move mutated the world")
	}
}

// TestTrapWardsRoomAgainstRed asserts a Blue trap seals a room against Red: a
// Red move into the trapped room and a Red breach of it are both rejected with
// reason "trapped" and leave the World unchanged, while Blue moves freely.
func TestTrapWardsRoomAgainstRed(t *testing.T) {
	w := buildFixture(t, 1)

	// Blue walks into the annex and wards it, then steps back to the hall.
	for _, m := range []Move{
		{Actor: "blue-1", Type: MoveMove, Target: "annex"},
		{Actor: "blue-1", Type: MoveAct, Kind: ActTrap},
		{Actor: "blue-1", Type: MoveMove, Target: "hall"},
		{Actor: "red-1", Type: MoveMove, Target: "hall"},
	} {
		if _, err := w.Apply(m); err != nil {
			t.Fatalf("setup move %+v: %v", m, err)
		}
	}
	before := w.Snapshot().Hash()

	out, err := w.Apply(Move{Actor: "red-1", Type: MoveMove, Target: "annex"})
	if !errors.Is(err, ErrTrapped) || out.Accepted || out.Reason != "trapped" {
		t.Fatalf("red move into ward: out=%+v err=%v, want rejected 'trapped'", out, err)
	}
	out, err = w.Apply(Move{Actor: "red-1", Type: MoveAct, Kind: ActBreach, Target: "annex"})
	if !errors.Is(err, ErrTrapped) || out.Accepted || out.Reason != "trapped" {
		t.Fatalf("red breach of ward: out=%+v err=%v, want rejected 'trapped'", out, err)
	}
	if w.Snapshot().Hash() != before {
		t.Fatal("rejected moves against a ward changed the world")
	}

	// Blue is never barred by its own ward.
	if _, err := w.Apply(Move{Actor: "blue-1", Type: MoveMove, Target: "annex"}); err != nil {
		t.Fatalf("blue move into its own ward: %v", err)
	}
}
