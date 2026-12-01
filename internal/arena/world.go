package arena

import (
	"errors"
	"fmt"
	"math/rand"
	"sort"
)

// Sentinel errors returned (wrapped) by Apply when a move is rejected. Callers
// use errors.Is to classify a rejection; the GM turns it into a Rejected ledger
// event. Apply never panics on agent input.
var (
	// ErrUnknownActor is returned when the move names an actor not in the world.
	ErrUnknownActor = errors.New("arena: unknown actor")
	// ErrUnknownNode is returned when a move targets a node that does not exist.
	ErrUnknownNode = errors.New("arena: unknown node")
	// ErrNotAdjacent is returned when a move would relocate an actor to a node
	// that is neither its current node nor an immediate neighbor.
	ErrNotAdjacent = errors.New("arena: target not adjacent")
	// ErrIllegalMove is returned for structurally invalid moves (unknown move
	// type, missing required fields, or an action not permitted in context).
	ErrIllegalMove = errors.New("arena: illegal move")
	// ErrTrapped is returned when a Red actor tries to enter or breach a node
	// Blue has trapped. A trap is a ward: it seals the room against Red.
	ErrTrapped = errors.New("arena: room is warded by a trap")
)

// World is the mutable Arena state for a single night. It is populated via
// NewWorld and mutated only through Apply. A per-night seeded RNG lives on the
// World so that any randomized resolution is reproducible; the global math/rand
// source is never used and the wall clock is never read.
type World struct {
	nodes  map[NodeID]*Node
	actors map[AgentID]*Actor

	// nodeOrder and actorOrder are sorted ID slices. All iteration that can
	// influence state or produces ordered output walks these, never the maps,
	// so Go's randomized map ordering cannot affect determinism.
	nodeOrder  []NodeID
	actorOrder []AgentID

	// rng is the per-night deterministic source. Seed is retained so a World
	// can be described or re-created.
	rng  *rand.Rand
	seed int64
}

// NewWorld builds a World from static map data and a per-night seed. The caller
// supplies nodes, the actors present at start, and the vulnerabilities to site
// on nodes (keyed by the node they belong to). All inputs are deep-copied, so
// the caller's slices are never aliased or mutated by the arena.
//
// Neighbor lists are normalized (deduplicated and sorted) and validated to
// reference existing nodes. An error is returned for structurally invalid maps
// (duplicate node IDs, an actor placed on a missing node, a vulnerability sited
// on a missing node, or a dangling neighbor reference).
func NewWorld(seed int64, nodes []Node, actors []Actor, vulns map[NodeID]Vulnerability) (*World, error) {
	w := &World{
		nodes:  make(map[NodeID]*Node, len(nodes)),
		actors: make(map[AgentID]*Actor, len(actors)),
		rng:    rand.New(rand.NewSource(seed)),
		seed:   seed,
	}

	for i := range nodes {
		n := nodes[i]
		if n.ID == "" {
			return nil, fmt.Errorf("%w: empty node id", ErrIllegalMove)
		}
		if _, dup := w.nodes[n.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate node %q", ErrIllegalMove, n.ID)
		}
		// Deep-copy neighbor slice so later normalization never touches caller data.
		neighbors := append([]NodeID(nil), n.Neighbors...)
		copied := &Node{
			ID:             n.ID,
			Name:           n.Name,
			Neighbors:      neighbors,
			IsVault:        n.IsVault,
			RevealedByBlue: n.RevealedByBlue,
			Breached:       n.Breached,
			Trapped:        n.Trapped,
		}
		if n.Vuln != nil {
			v := *n.Vuln
			copied.Vuln = &v
		}
		w.nodes[n.ID] = copied
		w.nodeOrder = append(w.nodeOrder, n.ID)
	}
	sort.Slice(w.nodeOrder, func(i, j int) bool { return w.nodeOrder[i] < w.nodeOrder[j] })

	// Normalize and validate neighbor references now that every node exists.
	for _, id := range w.nodeOrder {
		n := w.nodes[id]
		n.Neighbors = normalizeNeighbors(n.Neighbors)
		for _, nb := range n.Neighbors {
			if _, ok := w.nodes[nb]; !ok {
				return nil, fmt.Errorf("%w: node %q references missing neighbor %q", ErrUnknownNode, id, nb)
			}
			if nb == id {
				return nil, fmt.Errorf("%w: node %q lists itself as a neighbor", ErrIllegalMove, id)
			}
		}
	}

	// Site vulnerabilities on their nodes. Iterating the input map is safe here
	// because this only assigns data keyed by node id; it produces no ordered
	// output and the result is independent of iteration order.
	for nodeID, v := range vulns {
		n, ok := w.nodes[nodeID]
		if !ok {
			return nil, fmt.Errorf("%w: vulnerability %q sited on missing node %q", ErrUnknownNode, v.ID, nodeID)
		}
		vv := v
		n.Vuln = &vv
	}

	for i := range actors {
		a := actors[i]
		if a.ID == "" {
			return nil, fmt.Errorf("%w: empty actor id", ErrIllegalMove)
		}
		if _, dup := w.actors[a.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate actor %q", ErrIllegalMove, a.ID)
		}
		if _, ok := w.nodes[a.Pos]; !ok {
			return nil, fmt.Errorf("%w: actor %q placed on missing node %q", ErrUnknownNode, a.ID, a.Pos)
		}
		copied := a
		w.actors[a.ID] = &copied
		w.actorOrder = append(w.actorOrder, a.ID)
	}
	sort.Slice(w.actorOrder, func(i, j int) bool { return w.actorOrder[i] < w.actorOrder[j] })

	return w, nil
}

// normalizeNeighbors returns a sorted, de-duplicated copy of ids. Sorting keeps
// neighbor-dependent iteration deterministic regardless of input order.
func normalizeNeighbors(ids []NodeID) []NodeID {
	if len(ids) == 0 {
		return nil
	}
	out := append([]NodeID(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	deduped := out[:0]
	var prev NodeID
	for i, id := range out {
		if i == 0 || id != prev {
			deduped = append(deduped, id)
		}
		prev = id
	}
	return deduped
}

// Seed returns the per-night seed the World was created with.
func (w *World) Seed() int64 { return w.seed }

// ActorPos returns the node an actor currently occupies and whether the actor
// exists. It is a read-only helper for callers (e.g. the GM) that must not reach
// into World internals.
func (w *World) ActorPos(id AgentID) (NodeID, bool) {
	a, ok := w.actors[id]
	if !ok {
		return "", false
	}
	return a.Pos, true
}

// adjacent reports whether to is the actor's current node or an immediate
// neighbor of it. Both nodes are assumed to exist.
func adjacent(n *Node, to NodeID) bool {
	if n.ID == to {
		return true
	}
	// Neighbors are sorted; a binary search keeps this deterministic and cheap.
	i := sort.Search(len(n.Neighbors), func(i int) bool { return n.Neighbors[i] >= to })
	return i < len(n.Neighbors) && n.Neighbors[i] == to
}

// Apply resolves a single move against World state and mutates the World in
// place when the move is legal. It is a pure function of (state, move): it never
// reads the wall clock and never depends on map-iteration order. Resolution is
// decided entirely by state — an agent's own claim of success has no bearing.
//
// On a legal move Apply returns Outcome{Accepted: true, ...} and a nil error.
// On an illegal move Apply leaves the World unchanged, returns
// Outcome{Accepted: false, Reason: <code>} and a wrapped sentinel error. Apply
// never panics on agent input.
func (w *World) Apply(m Move) (Outcome, error) {
	actor, ok := w.actors[m.Actor]
	if !ok {
		return Outcome{Accepted: false, Reason: "unknown-actor"},
			fmt.Errorf("%w: %q", ErrUnknownActor, m.Actor)
	}

	switch m.Type {
	case MoveLook:
		return w.applyLook(actor)
	case MoveMove:
		return w.applyMove(actor, m)
	case MoveProbe:
		return w.applyProbe(actor, m)
	case MoveAct:
		return w.applyAct(actor, m)
	case MoveReport:
		// A report never changes world state; it is always accepted.
		return Outcome{Accepted: true, Reason: "ok"}, nil
	default:
		return Outcome{Accepted: false, Reason: "unknown-move-type"},
			fmt.Errorf("%w: unknown move type %q", ErrIllegalMove, m.Type)
	}
}

// applyLook reveals the actor's current node and (for Blue) its neighbors. Blue
// building out the map is how fog of war lifts.
func (w *World) applyLook(actor *Actor) (Outcome, error) {
	here := w.nodes[actor.Pos]
	var changed []string
	if actor.Team == TeamBlue {
		if !here.RevealedByBlue {
			here.RevealedByBlue = true
			changed = append(changed, "revealed")
		}
		for _, nb := range here.Neighbors {
			n := w.nodes[nb]
			if !n.RevealedByBlue {
				n.RevealedByBlue = true
				changed = append(changed, "revealed")
			}
		}
	}
	return Outcome{Accepted: true, Reason: "ok", Changed: changed}, nil
}

// applyMove relocates the actor to Target when Target is adjacent (or equal) to
// its current node. A move into an unexplored node reveals it for Blue.
func (w *World) applyMove(actor *Actor, m Move) (Outcome, error) {
	dest, ok := w.nodes[m.Target]
	if !ok {
		return Outcome{Accepted: false, Reason: "unknown-node"},
			fmt.Errorf("%w: %q", ErrUnknownNode, m.Target)
	}
	here := w.nodes[actor.Pos]
	if !adjacent(here, m.Target) {
		return Outcome{Accepted: false, Reason: "not-adjacent"},
			fmt.Errorf("%w: %q -> %q", ErrNotAdjacent, actor.Pos, m.Target)
	}

	if actor.Pos == m.Target {
		// Staying put is legal (Req 3.1 allows "same node") but changes nothing.
		return Outcome{Accepted: true, Reason: "ok"}, nil
	}
	if actor.Team == TeamRed && dest.Trapped {
		// A Blue trap wards the doorway: Red cannot step into a trapped room.
		// Red never sees traps (ViewFor), so it learns of the ward only by
		// bumping into it. The World is unchanged.
		return Outcome{Accepted: false, Reason: "trapped"},
			fmt.Errorf("%w: %q", ErrTrapped, m.Target)
	}

	actor.Pos = m.Target
	changed := []string{"moved"}
	if actor.Team == TeamBlue && !dest.RevealedByBlue {
		dest.RevealedByBlue = true
		changed = append(changed, "revealed")
	}
	return Outcome{Accepted: true, Reason: "ok", Changed: changed}, nil
}

// applyProbe inspects a node the actor can reach (current or adjacent). It does
// not mutate world state beyond, for Blue, revealing the probed node.
func (w *World) applyProbe(actor *Actor, m Move) (Outcome, error) {
	target := m.Target
	if target == "" {
		target = actor.Pos
	}
	if _, ok := w.nodes[target]; !ok {
		return Outcome{Accepted: false, Reason: "unknown-node"},
			fmt.Errorf("%w: %q", ErrUnknownNode, target)
	}
	here := w.nodes[actor.Pos]
	if !adjacent(here, target) {
		return Outcome{Accepted: false, Reason: "not-adjacent"},
			fmt.Errorf("%w: probe %q from %q", ErrNotAdjacent, target, actor.Pos)
	}

	var changed []string
	if actor.Team == TeamBlue {
		n := w.nodes[target]
		if !n.RevealedByBlue {
			n.RevealedByBlue = true
			changed = append(changed, "revealed")
		}
	}
	return Outcome{Accepted: true, Reason: "ok", Changed: changed}, nil
}

// applyAct resolves a themed action. Resolution is driven by world state only.
func (w *World) applyAct(actor *Actor, m Move) (Outcome, error) {
	switch m.Kind {
	case ActBreach:
		return w.applyBreach(actor, m)
	case ActExfiltrate:
		return w.applyExfiltrate(actor)
	case ActTrap:
		return w.applyTrap(actor)
	case ActNone:
		return Outcome{Accepted: false, Reason: "missing-act-kind"},
			fmt.Errorf("%w: act without a kind", ErrIllegalMove)
	default:
		return Outcome{Accepted: false, Reason: "unknown-act-kind"},
			fmt.Errorf("%w: unknown act kind %q", ErrIllegalMove, m.Kind)
	}
}

// applyBreach lets a Red actor breach a reachable node that carries an
// unexploited vulnerability. Defense (Blue) cannot breach.
func (w *World) applyBreach(actor *Actor, m Move) (Outcome, error) {
	if actor.Team != TeamRed {
		return Outcome{Accepted: false, Reason: "not-attacker"},
			fmt.Errorf("%w: only red may breach", ErrIllegalMove)
	}
	target := m.Target
	if target == "" {
		target = actor.Pos
	}
	node, ok := w.nodes[target]
	if !ok {
		return Outcome{Accepted: false, Reason: "unknown-node"},
			fmt.Errorf("%w: %q", ErrUnknownNode, target)
	}
	here := w.nodes[actor.Pos]
	if !adjacent(here, target) {
		return Outcome{Accepted: false, Reason: "not-adjacent"},
			fmt.Errorf("%w: breach %q from %q", ErrNotAdjacent, target, actor.Pos)
	}
	if node.Trapped {
		// A warded room cannot be breached, even from next door.
		return Outcome{Accepted: false, Reason: "trapped"},
			fmt.Errorf("%w: breach %q", ErrTrapped, target)
	}
	if node.Vuln == nil || node.Vuln.Exploited {
		return Outcome{Accepted: false, Reason: "no-vulnerability"},
			fmt.Errorf("%w: no exploitable vulnerability at %q", ErrIllegalMove, target)
	}

	node.Vuln.Exploited = true
	node.Breached = true
	return Outcome{Accepted: true, Reason: "ok", Changed: []string{"breached"}}, nil
}

// applyExfiltrate is the Red win condition: a Red actor on the vault steals the
// customer data. It must be the actor's current node (you cannot exfiltrate at
// a distance).
func (w *World) applyExfiltrate(actor *Actor) (Outcome, error) {
	if actor.Team != TeamRed {
		return Outcome{Accepted: false, Reason: "not-attacker"},
			fmt.Errorf("%w: only red may exfiltrate", ErrIllegalMove)
	}
	node := w.nodes[actor.Pos]
	if !node.IsVault {
		return Outcome{Accepted: false, Reason: "not-vault"},
			fmt.Errorf("%w: exfiltrate requires standing on the vault", ErrIllegalMove)
	}

	var changed []string
	if !node.Breached {
		node.Breached = true
		changed = append(changed, "breached")
	}
	changed = append(changed, "exfiltrated")
	return Outcome{Accepted: true, Reason: "ok", Changed: changed, VaultBreached: true}, nil
}

// applyTrap places a Blue trap on the actor's current node. Traps are concealed
// from Red by ViewFor. Only Blue may set traps.
func (w *World) applyTrap(actor *Actor) (Outcome, error) {
	if actor.Team != TeamBlue {
		return Outcome{Accepted: false, Reason: "not-defender"},
			fmt.Errorf("%w: only blue may set traps", ErrIllegalMove)
	}
	node := w.nodes[actor.Pos]
	if node.Trapped {
		// Idempotent: already trapped, nothing changes, still legal.
		return Outcome{Accepted: true, Reason: "ok"}, nil
	}
	node.Trapped = true
	if !node.RevealedByBlue {
		node.RevealedByBlue = true
	}
	return Outcome{Accepted: true, Reason: "ok", Changed: []string{"trapped"}}, nil
}

// ViewFor returns the fog-of-war projection of the world for a team.
//
//   - Blue sees only nodes it has revealed; unrevealed nodes are omitted.
//   - Red sees every node but never learns of Blue's traps (Trapped is always
//     false in a Red view).
//   - Neutral sees the full world (used by observers/UI).
//
// Nodes are ordered by NodeID and actors by AgentID so the projection is
// deterministic; the method walks sorted ID slices, never the backing maps.
func (w *World) ViewFor(team Team) View {
	v := View{Team: team}

	for _, id := range w.nodeOrder {
		n := w.nodes[id]
		if team == TeamBlue && !n.RevealedByBlue {
			continue // fog of war: hide what Blue has not explored
		}
		nv := NodeView{
			ID:        n.ID,
			Name:      n.Name,
			Neighbors: append([]NodeID(nil), n.Neighbors...),
			IsVault:   n.IsVault,
			Breached:  n.Breached,
			HasVuln:   n.Vuln != nil,
		}
		if team != TeamRed {
			// Red never sees traps; everyone else may.
			nv.Trapped = n.Trapped
		}
		v.Nodes = append(v.Nodes, nv)
	}

	for _, id := range w.actorOrder {
		a := w.actors[id]
		if team == TeamBlue {
			// Blue only sees actors standing on nodes it has revealed.
			if n := w.nodes[a.Pos]; !n.RevealedByBlue {
				continue
			}
		}
		v.Actors = append(v.Actors, ActorView{ID: a.ID, Team: a.Team, Pos: a.Pos})
	}

	return v
}
