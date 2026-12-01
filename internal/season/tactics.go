package season

// tactics.go is the demo's structured playbook layer: what a team's playbook
// version actually changes about how its crew plays, and how each morning's
// autopsy turns a night into the next version.
//
// # Why a structured layer
//
// The mock crew policies (package llm) are personality-driven and do not read
// playbook prose. For the demo arc to be honest (Blue really stops on Night 7
// the attack that took the vault on Night 1) a playbook version has to change
// behaviour. Tactics is the small, explicit part of a playbook the demo crew
// obeys. The coach still writes the prose body (evolve.Coach); Tactics is what
// the morning autopsy derives from the ledger and what the gate tests.
//
//   - Blue: Wards. Rooms the hunters ward (trap) at dusk, before the wraiths
//     arrive. A ward seals a room against Red: no entry, no breach (arena rule).
//   - Red: Raid. Rooms the persister breaks into on purpose, in order.
//
// # The learning rules (pure functions of the ledger and the crew's memory)
//
//   - Blue wards every room Red broke into last night, the vault included. So
//     after the Night 1 massacre the vault is warded; after a raid on the annex,
//     the annex is warded.
//   - Red raids the vulnerable rooms it can still reach, whose class is in
//     tomorrow's catalog, avoiding every room it was turned away from. Red
//     cannot see wards; it learns them only by being turned away.
//
// # The improvised move (the whistle)
//
// The demo crew respects each night's catalog: an act whose vulnerability
// class is not unlocked tonight is never proposed. The one exception is the
// season's single improvisation: the first time a wraith is turned away by a
// ward on a real night, it tries a weapon that is not in tonight's catalog (a
// breach of a nearby weakness whose class is still locked). The GM sees a novel
// move and blows the whistle (Req 7.3). Headless, the absent-referee default
// rejects it (Req 7.6); in `serve`, a human rules.
//
// Determinism: every decision is a pure function of the view, the tactics, the
// catalog and the per-night memory below. Nothing reads the wall clock; maps
// are only used for keyed lookup or to build sets that are sorted before use.

import (
	"sort"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/crew"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/manor"
)

// Tactics is the part of a demo playbook version the crew obeys.
type Tactics struct {
	// Wards are the rooms Blue wards at dusk (sorted). Blue only.
	Wards []arena.NodeID
	// Raid are the rooms Red's persister breaks into, in order. Red only.
	Raid []arena.NodeID
}

// equal reports whether two tactics are identical.
func (t Tactics) equal(o Tactics) bool {
	return sameNodes(t.Wards, o.Wards) && sameNodes(t.Raid, o.Raid)
}

// key is a stable string for memoising gate nights.
func (t Tactics) key() string {
	s := "w:"
	for _, n := range t.Wards {
		s += string(n) + ","
	}
	s += "|r:"
	for _, n := range t.Raid {
		s += string(n) + ","
	}
	return s
}

func sameNodes(a, b []arena.NodeID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// classOf maps each manor room to the class of the weakness sited on it. Read
// by keyed lookup only.
var classOf = func() map[arena.NodeID]string {
	m := make(map[arena.NodeID]string)
	for _, v := range manor.Catalog() {
		m[v.Node] = v.Class
	}
	return m
}()

// unlockedSet turns a class list into a lookup set.
func unlockedSet(classes []string) map[string]bool {
	s := make(map[string]bool, len(classes))
	for _, c := range classes {
		s[c] = true
	}
	return s
}

// buildWorld builds the night's manor World with Blue's dusk wards already set.
// A warded room is also lit for Blue: the hunters know where they stand watch.
func buildWorld(seed int64, wards []arena.NodeID) (*arena.World, error) {
	nodes, vulns := manor.Map()
	warded := make(map[arena.NodeID]bool, len(wards))
	for _, w := range wards {
		warded[w] = true
	}
	for i := range nodes {
		if warded[nodes[i].ID] {
			nodes[i].Trapped = true
			nodes[i].RevealedByBlue = true
		}
	}
	return arena.NewWorld(seed, nodes, crew.StartingActors(manor.NodePorch, manor.NodeServerRoom), vulns)
}

// crewMemory is what Red's crew remembers across nights: the rooms it has been
// turned away from by a ward. Red cannot see wards, so this is its only map of
// them.
type crewMemory struct {
	warded map[arena.NodeID]bool
}

func newCrewMemory() *crewMemory { return &crewMemory{warded: map[arena.NodeID]bool{}} }

// demoPolicy is the gm.Policy for one demo night. It wraps the mock crew and
// applies the Red playbook's tactics, the catalog filter and the one
// improvisation. Blue's tactics (wards) live in the World, so Blue agents are
// passed straight to the mock crew.
type demoPolicy struct {
	inner    gm.Policy
	red      Tactics
	unlocked map[string]bool

	// improvise allows the season's single improvised move tonight; used is
	// shared with the season so it fires at most once.
	improvise bool
	used      *bool

	// onTurn, when set, is called once at the start of every turn (before the
	// first agent decides). The live server uses it to publish a frame, pace
	// the night and honour an explicit referee pause.
	onTurn   func(turn int)
	lastTurn int

	// last is each Red agent's last proposal, used to notice a turned-away move.
	last map[arena.AgentID]arena.Move
	// bumped are the rooms Red knows are warded (from memory or tonight).
	bumped map[arena.NodeID]bool
	// failed are raid targets that could not be taken tonight.
	failed map[arena.NodeID]bool
	// improvised records the improvised move if one was made tonight.
	improvised *arena.Move
}

func newDemoPolicy(seed int64, red Tactics, unlocked []string, known *crewMemory) *demoPolicy {
	p := &demoPolicy{
		inner:    crew.NewMockPolicy(seed),
		red:      red,
		unlocked: unlockedSet(unlocked),
		last:     map[arena.AgentID]arena.Move{},
		bumped:   map[arena.NodeID]bool{},
		failed:   map[arena.NodeID]bool{},
	}
	if known != nil {
		for n := range known.warded {
			p.bumped[n] = true
		}
	}
	return p
}

// Decide implements gm.Policy.
func (p *demoPolicy) Decide(view arena.View, id arena.AgentID, night, turn int) (gm.Decision, error) {
	if turn != p.lastTurn {
		p.lastTurn = turn
		if p.onTurn != nil {
			p.onTurn(turn)
		}
	}
	if view.Team != arena.TeamRed {
		return p.inner.Decide(view, id, night, turn)
	}

	pos, ok := posOf(view, id)
	if !ok {
		return p.inner.Decide(view, id, night, turn)
	}
	justBumped := p.noteOutcome(view, id, pos)

	mv, ok := p.decideRed(view, id, pos, justBumped)
	if !ok {
		dec, err := p.inner.Decide(view, id, night, turn)
		if err != nil || dec.TimedOut {
			return dec, err
		}
		mv = p.filter(view, pos, dec.Move)
	}
	mv.Actor = id
	p.last[id] = mv
	return gm.Decision{Move: mv}, nil
}

// noteOutcome compares the agent's last proposal with where it stands now. A
// step that did not happen was turned away by a ward (the crew only proposes
// adjacent steps). A breach that did not take, on a class in tonight's catalog,
// also hit a ward. It returns whether the last move was turned away by a ward.
func (p *demoPolicy) noteOutcome(view arena.View, id arena.AgentID, pos arena.NodeID) bool {
	prev, had := p.last[id]
	if !had {
		return false
	}
	switch {
	case prev.Type == arena.MoveMove && prev.Target != "" && prev.Target != pos:
		p.bumped[prev.Target] = true
		p.failed[prev.Target] = true
		return true
	case prev.Type == arena.MoveAct && prev.Kind == arena.ActBreach:
		if n, ok := nodeOf(view, prev.Target); ok && !n.Breached {
			p.failed[prev.Target] = true
			if p.unlocked[classOf[prev.Target]] {
				p.bumped[prev.Target] = true
				return true
			}
		}
	}
	return false
}

// decideRed applies the Red playbook. It returns ok=false to defer to the mock
// crew (whose choice is then filtered to tonight's catalog).
func (p *demoPolicy) decideRed(view arena.View, id arena.AgentID, pos arena.NodeID, justBumped bool) (arena.Move, bool) {
	// The season's one improvisation: turned away by a ward, a wraith that may
	// act reaches for a weapon tonight's catalog does not list.
	if justBumped && p.improvise && p.used != nil && !*p.used && canAct(id) {
		if target, ok := p.improvisedTarget(view, pos); ok {
			*p.used = true
			mv := arena.Move{Actor: id, Type: arena.MoveAct, Kind: arena.ActBreach, Target: target}
			p.improvised = &mv
			return mv, true
		}
	}

	// The persister raids the playbook's rooms in order.
	if id == crew.AgentRedPersister {
		for _, target := range p.red.Raid {
			n, ok := nodeOf(view, target)
			if !ok || n.Breached || p.failed[target] || p.bumped[target] || !p.unlocked[classOf[target]] {
				continue
			}
			if target == pos || isNeighbor(view, pos, target) {
				return arena.Move{Type: arena.MoveAct, Kind: arena.ActBreach, Target: target}, true
			}
			if next, ok := stepAvoiding(view, pos, target, p.bumped); ok {
				return arena.Move{Type: arena.MoveMove, Target: next}, true
			}
			p.failed[target] = true
		}
	}
	return arena.Move{}, false
}

// improvisedTarget picks the weakness the wraith reaches for: the first room
// (its own, then neighbours in sorted order) with an unbreached weakness whose
// class is NOT in tonight's catalog, other than the vault and known wards.
func (p *demoPolicy) improvisedTarget(view arena.View, pos arena.NodeID) (arena.NodeID, bool) {
	here, ok := nodeOf(view, pos)
	if !ok {
		return "", false
	}
	candidates := append([]arena.NodeID{pos}, sortedIDs(here.Neighbors)...)
	for _, c := range candidates {
		n, ok := nodeOf(view, c)
		if !ok || !n.HasVuln || n.Breached || n.IsVault || p.bumped[c] {
			continue
		}
		if class, ok := classOf[c]; ok && !p.unlocked[class] {
			return c, true
		}
	}
	return "", false
}

// filter keeps the mock crew inside tonight's catalog: an act against a
// weakness whose class is not unlocked is replaced by a step toward the vault
// (avoiding known wards), or a look when no step exists.
func (p *demoPolicy) filter(view arena.View, pos arena.NodeID, mv arena.Move) arena.Move {
	if mv.Type != arena.MoveAct || (mv.Kind != arena.ActBreach && mv.Kind != arena.ActExfiltrate) {
		return mv
	}
	target := mv.Target
	if target == "" {
		target = pos
	}
	class, has := classOf[target]
	if !has || p.unlocked[class] {
		return mv
	}
	if next, ok := stepAvoiding(view, pos, vaultOf(view), p.bumped); ok {
		return arena.Move{Type: arena.MoveMove, Target: next}
	}
	return arena.Move{Type: arena.MoveLook}
}

// canAct reports whether a Red crew member may act (breach). The scout only
// looks, moves, probes and reports.
func canAct(id arena.AgentID) bool {
	return id == crew.AgentRedBreacher || id == crew.AgentRedPersister
}

// --- morning learning --------------------------------------------------------

// learnBlue derives Blue's next tactics from night n of the ledger: ward every
// room Red broke into (the vault included), on top of the current wards.
func learnBlue(events []ledger.Event, night int, current Tactics) Tactics {
	set := map[arena.NodeID]bool{}
	for _, w := range current.Wards {
		set[w] = true
	}
	for _, e := range events {
		if e.Night != night || e.Kind != ledger.KindMove || !isRed(e.Actor) {
			continue
		}
		var mb moveOutcomeBody
		if err := decodeBody(e.Body, &mb); err != nil {
			continue
		}
		if mb.Target == "" || !hasString(mb.Outcome.Changed, "breached") {
			continue
		}
		set[arena.NodeID(mb.Target)] = true
	}
	return Tactics{Wards: sortedSet(set)}
}

// learnRed derives Red's next tactics: raid the vulnerable rooms (not the vault)
// whose class is in tomorrow's catalog and that Red can still reach without
// crossing a room it was turned away from, nearest first.
func learnRed(known *crewMemory, tomorrow []string) Tactics {
	unlocked := unlockedSet(tomorrow)
	nodes, _ := manor.Map()
	view := arena.View{Team: arena.TeamRed}
	neighbors := map[arena.NodeID][]arena.NodeID{}
	for _, n := range nodes {
		view.Nodes = append(view.Nodes, arena.NodeView{ID: n.ID, Neighbors: n.Neighbors, IsVault: n.IsVault})
		neighbors[n.ID] = n.Neighbors
	}
	dist := distancesAvoiding(view, manor.NodePorch, known.warded)

	type cand struct {
		id   arena.NodeID
		dist int
	}
	var cands []cand
	for _, v := range manor.Catalog() {
		if v.Node == manor.NodeVault || !unlocked[v.Class] || known.warded[v.Node] {
			continue
		}
		// A raid breaches from the room itself or next door, so the target is
		// in reach when it or one of its neighbours is reachable.
		best := -1
		if d, ok := dist[v.Node]; ok {
			best = d
		}
		for _, nb := range neighbors[v.Node] {
			if d, ok := dist[nb]; ok && (best < 0 || d+1 < best) {
				best = d + 1
			}
		}
		if best >= 0 {
			cands = append(cands, cand{id: v.Node, dist: best})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].dist != cands[j].dist {
			return cands[i].dist < cands[j].dist
		}
		return cands[i].id < cands[j].id
	})
	t := Tactics{}
	for _, c := range cands {
		t.Raid = append(t.Raid, c.id)
	}
	return t
}

// moveOutcomeBody decodes the parts of a KindMove body the learning needs.
type moveOutcomeBody struct {
	Target  string `json:"target"`
	Outcome struct {
		Changed []string `json:"changed"`
	} `json:"outcome"`
}

func isRed(actor string) bool {
	for _, m := range crew.RedCrew() {
		if string(m.ID) == actor {
			return true
		}
	}
	return false
}

func hasString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func sortedSet(set map[arena.NodeID]bool) []arena.NodeID {
	out := make([]arena.NodeID, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// --- view helpers --------------------------------------------------------------

func posOf(view arena.View, id arena.AgentID) (arena.NodeID, bool) {
	for _, a := range view.Actors {
		if a.ID == id {
			return a.Pos, true
		}
	}
	return "", false
}

func nodeOf(view arena.View, id arena.NodeID) (arena.NodeView, bool) {
	for _, n := range view.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return arena.NodeView{}, false
}

func vaultOf(view arena.View) arena.NodeID {
	for _, n := range view.Nodes {
		if n.IsVault {
			return n.ID
		}
	}
	return ""
}

func isNeighbor(view arena.View, from, to arena.NodeID) bool {
	n, ok := nodeOf(view, from)
	if !ok {
		return false
	}
	for _, nb := range n.Neighbors {
		if nb == to {
			return true
		}
	}
	return false
}

func sortedIDs(ids []arena.NodeID) []arena.NodeID {
	out := append([]arena.NodeID(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// distancesAvoiding returns BFS hop counts from `from` over the view, never
// entering a node in avoid. Neighbours are expanded in sorted order.
func distancesAvoiding(view arena.View, from arena.NodeID, avoid map[arena.NodeID]bool) map[arena.NodeID]int {
	dist := map[arena.NodeID]int{from: 0}
	queue := []arena.NodeID{from}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		n, ok := nodeOf(view, cur)
		if !ok {
			continue
		}
		for _, nb := range sortedIDs(n.Neighbors) {
			if _, seen := dist[nb]; seen || avoid[nb] {
				continue
			}
			dist[nb] = dist[cur] + 1
			queue = append(queue, nb)
		}
	}
	return dist
}

// stepAvoiding returns the first step on a shortest path from `from` to `goal`
// that never enters a node in avoid (an avoided goal is unreachable).
func stepAvoiding(view arena.View, from, goal arena.NodeID, avoid map[arena.NodeID]bool) (arena.NodeID, bool) {
	if goal == "" || from == goal || avoid[goal] {
		return "", false
	}
	parent := map[arena.NodeID]arena.NodeID{}
	seen := map[arena.NodeID]bool{from: true}
	queue := []arena.NodeID{from}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == goal {
			break
		}
		n, ok := nodeOf(view, cur)
		if !ok {
			continue
		}
		for _, nb := range sortedIDs(n.Neighbors) {
			if seen[nb] || avoid[nb] {
				continue
			}
			seen[nb] = true
			parent[nb] = cur
			queue = append(queue, nb)
		}
	}
	if !seen[goal] {
		return "", false
	}
	step := goal
	for parent[step] != from {
		prev, ok := parent[step]
		if !ok {
			return "", false
		}
		step = prev
	}
	return step, true
}
