package llm

import (
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
)

// Mock is a fully deterministic Provider that needs no network and no
// credentials, so the whole game runs offline and in tests (Req 10.1).
//
// Determinism: Complete derives its output purely from the request fields
// (System, Prompt, Seed) via a stable FNV hash. The same inputs always produce
// the identical Response — no wall clock, no unseeded randomness, no
// map-iteration order. It honors ctx: an already-cancelled or expired context
// returns ErrTimeout before any work, which lets tests exercise the GM's
// pass-as-timeout path without sleeping.
type Mock struct{}

// NewMock returns a deterministic mock provider.
func NewMock() *Mock { return &Mock{} }

// Name identifies the provider.
func (*Mock) Name() string { return "mock" }

// Complete returns a reproducible canned completion. The text is a short,
// stable function of the prompt hash so different prompts yield visibly
// different (but repeatable) output; TokensUsed is a deterministic estimate
// derived from the input size, clamped to the request's MaxTokens when set.
func (*Mock) Complete(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, contextErr(err)
	}
	h := hash64(req.Seed, req.System, req.Prompt)
	text := fmt.Sprintf("mock-completion-%016x", h)
	tokens := 8 + len(req.System)/4 + len(req.Prompt)/4
	if req.MaxTokens > 0 && tokens > req.MaxTokens {
		tokens = req.MaxTokens
	}
	return Response{Text: text, TokensUsed: tokens}, nil
}

// hash64 folds a seed and a sequence of strings into a stable 64-bit value. It
// uses FNV-1a (order- and content-sensitive) so the same inputs always hash to
// the same number across runs and machines.
func hash64(seed int64, parts ...string) uint64 {
	h := fnv.New64a()
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(seed))
	_, _ = h.Write(b[:])
	for _, p := range parts {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0}) // separator so ["a","b"] != ["ab"]
	}
	return h.Sum64()
}

// Personality is one of the three scripted mock strategies. Each turns an
// arena.View into a single move with a distinct, deterministic style so that
// gates and Elo divergence (task 11) are demonstrable without any LLM.
type Personality string

const (
	// Naive explores simply and deterministically: it looks first to lift fog,
	// then takes the lexicographically-first legal step. No goal-seeking.
	Naive Personality = "naive"
	// Greedy drives straight at the objective: Red beelines toward the vault
	// and breaches/exfiltrates at the first opportunity; Blue beelines toward
	// the vault to guard it.
	Greedy Personality = "greedy"
	// Cautious plays conservatively: it probes and (for Blue) traps far more
	// than it advances, revealing the map before committing.
	Cautious Personality = "cautious"
)

// Policy is a deterministic gm.Policy driven by a Personality. It is how the
// mock provider feeds the Game Master: given an agent's fog-filtered view it
// returns a single move, reproducibly, for the same seed and inputs.
//
// It implements gm.Policy, so the GM (task 6) can run an entire night on mock
// agents with no network. Different personalities produce distinct move
// sequences from the same starting view, which is what makes Elo divergence
// observable later.
type Policy struct {
	// Personality selects the strategy (naive, greedy, cautious).
	Personality Personality
	// Team is the side this policy plays. It decides goal direction (Red aims
	// to breach/exfiltrate; Blue aims to reveal/guard/trap) and which acts are
	// legal for the agent.
	Team arena.Team
	// Seed makes any tie-breaking reproducible. Two policies with the same
	// personality, team, seed and view always choose the identical move.
	Seed int64
	// TokenCost is the fixed token cost reported for each decision, charged
	// against the agent's budget by the GM. Zero is valid (a free scripted
	// policy). It never reads the wall clock.
	TokenCost int
}

// NewPolicy builds a mock gm.Policy for a personality and team.
func NewPolicy(p Personality, team arena.Team, seed int64) *Policy {
	return &Policy{Personality: p, Team: team, Seed: seed}
}

// compile-time assertion that *Policy satisfies the GM's seam.
var _ gm.Policy = (*Policy)(nil)

// Decide chooses one move for the agent from its view. It never reads arena
// internals (only the View the GM grants), never claims success (the GM
// resolves the move), and is deterministic: the same personality, team, seed,
// view and (night, turn) always yield the same Decision.
func (p *Policy) Decide(view arena.View, agentID arena.AgentID, night, turn int) (gm.Decision, error) {
	mv := p.choose(view, agentID, night, turn)
	mv.Actor = agentID // the GM overrides this too, but set it for clarity.
	return gm.Decision{Move: mv, TokenCost: p.TokenCost}, nil
}

// choose is the deterministic move chooser. It locates the acting agent in the
// view, then dispatches on personality. Every branch returns a legal-looking
// move; if the agent is not visible in its own view (should not happen) it
// falls back to a harmless look.
func (p *Policy) choose(view arena.View, agentID arena.AgentID, night, turn int) arena.Move {
	self, ok := actorPos(view, agentID)
	if !ok {
		return arena.Move{Type: arena.MoveLook}
	}
	switch p.Personality {
	case Greedy:
		return p.chooseGreedy(view, self, night, turn)
	case Cautious:
		return p.chooseCautious(view, self, agentID, night, turn)
	case Naive:
		fallthrough
	default:
		return p.chooseNaive(view, self, night, turn)
	}
}

// chooseNaive is the simplest strategy. On the first look-opportunity it looks
// (lifting fog / orienting); otherwise it takes the lexicographically-first
// adjacent step, seeded only to break exact ties. It does not seek the vault.
func (p *Policy) chooseNaive(view arena.View, self arena.NodeView, night, turn int) arena.Move {
	// Turn 1 always looks: cheap, deterministic, and it reveals neighbours for
	// Blue. This also makes the naive sequence visibly different from greedy.
	if turn <= 1 {
		return arena.Move{Type: arena.MoveLook}
	}
	neighbors := sortedNeighbors(self)
	if len(neighbors) == 0 {
		return arena.Move{Type: arena.MoveLook}
	}
	// Seeded rotation among neighbours so repeated turns wander rather than
	// bounce between two rooms, but still fully deterministic.
	idx := int(hash64(p.Seed, "naive", string(self.ID), itoa(night), itoa(turn)) % uint64(len(neighbors)))
	return arena.Move{Type: arena.MoveMove, Target: neighbors[idx]}
}

// chooseGreedy drives straight at the objective — the fast, aggressive style.
// Red beelines to the vault along the shortest path and exfiltrates the instant
// it arrives, never detouring to breach side rooms (movement does not require a
// breach, so a detour only costs turns). Only when there is no forward step
// toward the vault does it fall back to breaching a vulnerable node it can reach
// — a last-resort shove rather than a wasteful habit. Blue greedy also beelines
// to the vault to guard it; it cannot breach, so on arrival it simply holds.
func (p *Policy) chooseGreedy(view arena.View, self arena.NodeView, night, turn int) arena.Move {
	if p.Team == arena.TeamRed && self.IsVault {
		return arena.Move{Type: arena.MoveAct, Target: self.ID, Kind: arena.ActExfiltrate}
	}

	// Primary drive: one step along the shortest known path to the vault.
	if next, ok := stepToward(view, self.ID, vaultID(view)); ok {
		return arena.Move{Type: arena.MoveMove, Target: next}
	}

	// No forward step (dead end or the vault is not yet visible). Red shoves at
	// any reachable vulnerable node to open the way; otherwise orient.
	if p.Team == arena.TeamRed {
		if self.HasVuln && !self.Breached {
			return arena.Move{Type: arena.MoveAct, Target: self.ID, Kind: arena.ActBreach}
		}
		if t, ok := firstVulnNeighbor(view, self); ok {
			return arena.Move{Type: arena.MoveAct, Target: t, Kind: arena.ActBreach}
		}
	}
	return arena.Move{Type: arena.MoveLook}
}

// chooseCautious plays slow and defensive. Blue cautious traps its current node
// (if untrapped) then probes before advancing; Red cautious probes a neighbour
// before committing to a breach. The style spends far more turns looking,
// probing and trapping than advancing, so Red cautious reaches the vault much
// later (or not at all) than Red greedy — a clear behavioural split for Elo.
func (p *Policy) chooseCautious(view arena.View, self arena.NodeView, agentID arena.AgentID, night, turn int) arena.Move {
	if p.Team == arena.TeamBlue {
		// Set a trap here if not already trapped; traps are the cautious
		// defender's signature move.
		if !self.Trapped {
			return arena.Move{Type: arena.MoveAct, Target: self.ID, Kind: arena.ActTrap}
		}
		// Otherwise probe a neighbour to map danger before moving.
		if t, ok := firstNeighbor(self); ok {
			return arena.Move{Type: arena.MoveProbe, Target: t}
		}
		return arena.Move{Type: arena.MoveLook}
	}

	// Red cautious: probe before breaching. On even turns, probe a neighbour;
	// on odd turns advance one careful step toward the vault. Only breach the
	// current node once standing on it (never reach past itself blindly).
	if self.IsVault {
		return arena.Move{Type: arena.MoveAct, Target: self.ID, Kind: arena.ActExfiltrate}
	}
	if turn%2 == 0 {
		if t, ok := firstNeighbor(self); ok {
			return arena.Move{Type: arena.MoveProbe, Target: t}
		}
	}
	if self.HasVuln && !self.Breached {
		return arena.Move{Type: arena.MoveAct, Target: self.ID, Kind: arena.ActBreach}
	}
	if next, ok := stepToward(view, self.ID, vaultID(view)); ok {
		return arena.Move{Type: arena.MoveMove, Target: next}
	}
	return arena.Move{Type: arena.MoveLook}
}

// --- view helpers: all read only the fog-filtered View, deterministically ---

// actorPos returns the view-node the given agent currently occupies.
func actorPos(view arena.View, id arena.AgentID) (arena.NodeView, bool) {
	var pos arena.NodeID
	found := false
	for _, a := range view.Actors {
		if a.ID == id {
			pos = a.Pos
			found = true
			break
		}
	}
	if !found {
		return arena.NodeView{}, false
	}
	return nodeByID(view, pos)
}

// nodeByID finds a node in the view by id.
func nodeByID(view arena.View, id arena.NodeID) (arena.NodeView, bool) {
	for _, n := range view.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return arena.NodeView{}, false
}

// vaultID returns the vault node id as seen in the view, if visible.
func vaultID(view arena.View) arena.NodeID {
	for _, n := range view.Nodes {
		if n.IsVault {
			return n.ID
		}
	}
	return ""
}

// sortedNeighbors returns a node's neighbours in sorted order (the View already
// sorts them, but copy-and-sort guards against any caller that does not).
func sortedNeighbors(n arena.NodeView) []arena.NodeID {
	out := append([]arena.NodeID(nil), n.Neighbors...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// firstNeighbor returns the lexicographically-first neighbour of a node.
func firstNeighbor(n arena.NodeView) (arena.NodeID, bool) {
	ns := sortedNeighbors(n)
	if len(ns) == 0 {
		return "", false
	}
	return ns[0], true
}

// firstVulnNeighbor returns the first neighbour (sorted) that carries an
// un-breached vulnerability — a breach target for a greedy attacker.
func firstVulnNeighbor(view arena.View, self arena.NodeView) (arena.NodeID, bool) {
	for _, id := range sortedNeighbors(self) {
		if n, ok := nodeByID(view, id); ok && n.HasVuln && !n.Breached {
			return id, true
		}
	}
	return "", false
}

// stepToward returns the next node to move to along a shortest path from `from`
// to `goal`, computed with a deterministic BFS over the view's adjacency. It
// returns false when the goal is unknown/invisible or unreachable in the view.
//
// Determinism: the BFS frontier is expanded in sorted neighbour order, so the
// first-discovered shortest path is a pure function of the view. The maps below
// are keyed lookups only; nothing ranges over them to produce output, so Go's
// map-iteration order cannot perturb the chosen step.
func stepToward(view arena.View, from, goal arena.NodeID) (arena.NodeID, bool) {
	if goal == "" || from == goal {
		return "", false
	}
	// Build adjacency from the view in a stable way.
	adj := make(map[arena.NodeID][]arena.NodeID, len(view.Nodes))
	known := make(map[arena.NodeID]bool, len(view.Nodes))
	for _, n := range view.Nodes {
		known[n.ID] = true
		adj[n.ID] = sortedNeighbors(n)
	}
	if !known[from] || !known[goal] {
		return "", false
	}

	// BFS recording the first parent of each discovered node.
	parent := make(map[arena.NodeID]arena.NodeID)
	visited := map[arena.NodeID]bool{from: true}
	queue := []arena.NodeID{from}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == goal {
			break
		}
		for _, nb := range adj[cur] {
			if !known[nb] || visited[nb] {
				continue
			}
			visited[nb] = true
			parent[nb] = cur
			queue = append(queue, nb)
		}
	}
	if !visited[goal] {
		return "", false
	}
	// Walk back from goal to the node whose parent is `from`.
	step := goal
	for parent[step] != from {
		pnode, ok := parent[step]
		if !ok {
			return "", false
		}
		step = pnode
	}
	return step, true
}

// itoa is a tiny int->string helper that keeps hash inputs stable and readable.
func itoa(i int) string {
	return strings.TrimSpace(fmt.Sprintf("%d", i))
}
