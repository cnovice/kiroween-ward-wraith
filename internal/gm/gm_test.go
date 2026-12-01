package gm_test

import (
	"encoding/json"
	"testing"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/replay"
	"ward-and-wraith/internal/sar"
)

// scriptedPolicy drives each agent through a fixed list of decisions, one per
// turn. It is the test seam for the GM's Policy interface: it never reads arena
// state and never claims success — it just hands the GM a move to resolve. When
// an agent's script runs out, it returns a timed-out decision (a pass), which is
// the natural "do nothing" for an agent with nothing left to try.
type scriptedPolicy struct {
	scripts map[arena.AgentID][]gm.Decision
	calls   map[arena.AgentID]int
}

func newScriptedPolicy() *scriptedPolicy {
	return &scriptedPolicy{
		scripts: make(map[arena.AgentID][]gm.Decision),
		calls:   make(map[arena.AgentID]int),
	}
}

// script sets the ordered decisions for one agent, one consumed per turn.
func (p *scriptedPolicy) script(id arena.AgentID, moves ...arena.Move) {
	decs := make([]gm.Decision, len(moves))
	for i, m := range moves {
		decs[i] = gm.Decision{Move: m}
	}
	p.scripts[id] = decs
}

func (p *scriptedPolicy) Decide(_ arena.View, id arena.AgentID, _, _ int) (gm.Decision, error) {
	i := p.calls[id]
	p.calls[id]++
	decs := p.scripts[id]
	if i >= len(decs) {
		// Script exhausted: pass the turn.
		return gm.Decision{TimedOut: true}, nil
	}
	return decs[i], nil
}

// mv is a small constructor for a non-act move.
func mv(t arena.MoveType, target arena.NodeID) arena.Move {
	return arena.Move{Type: t, Target: target}
}

// act is a small constructor for an act move.
func act(kind arena.ActKind, target arena.NodeID) arena.Move {
	return arena.Move{Type: arena.MoveAct, Target: target, Kind: kind}
}

// allMoves is the full set of move types, used for a permissive manifest in
// tests that are not exercising the allowed-move guardrail.
var allMoves = []arena.MoveType{
	arena.MoveLook, arena.MoveMove, arena.MoveProbe, arena.MoveAct, arena.MoveReport,
}

// allClasses is every vulnerability class in the manor catalog, used as the
// unlocked set when a test does not want novelty to fire.
func allClasses() []string {
	cat := manor.Catalog()
	out := make([]string, 0, len(cat))
	seen := map[string]struct{}{}
	for _, v := range cat {
		if _, ok := seen[v.Class]; ok {
			continue
		}
		seen[v.Class] = struct{}{}
		out = append(out, v.Class)
	}
	return out
}

// newManorGM builds a GM over the real Localhost Manor map with the two default
// starting actors registered in the SAR runtime. It returns the GM and the
// ledger store (for assertions).
func newManorGM(t *testing.T, cfg gm.Config) (*gm.GM, *ledger.Store) {
	t.Helper()

	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	reg, auth := sar.NewRegistry()
	registerManorCrew(t, reg)

	world, err := manor.NewWorld(cfg.Seed)
	if err != nil {
		t.Fatalf("build world: %v", err)
	}

	g, err := gm.New(world, reg, auth, store, 1, cfg)
	if err != nil {
		t.Fatalf("new gm: %v", err)
	}
	return g, store
}

// registerManorCrew registers the two default manor actors with permissive
// manifests. A big budget keeps budget out of the way for tests that are not
// about budget.
func registerManorCrew(t *testing.T, reg *sar.Registry) {
	t.Helper()
	manifests := []sar.Manifest{
		{
			ID: manor.AgentRedWraith, Team: arena.TeamRed, Role: sar.RoleBreacher,
			Persona: "wraith", Allowed: allMoves,
			Budget:   sar.Budget{Tokens: 100000, Moves: 1000},
			Playbook: sar.PlaybookRef{Team: arena.TeamRed, Version: 1},
		},
		{
			ID: manor.AgentBlueHunter, Team: arena.TeamBlue, Role: sar.RoleWatcher,
			Persona: "hunter", Allowed: allMoves,
			Budget:   sar.Budget{Tokens: 100000, Moves: 1000},
			Playbook: sar.PlaybookRef{Team: arena.TeamBlue, Version: 1},
		},
	}
	for _, m := range manifests {
		if err := reg.Register(m); err != nil {
			t.Fatalf("register %s: %v", m.ID, err)
		}
	}
}

// redToVault is the scripted route from the porch to the vault, finishing with
// an exfiltrate. Adjacency: porch→lobby→kitchen→boiler→passage→vault.
func redToVault() []arena.Move {
	return []arena.Move{
		mv(arena.MoveMove, manor.NodeLobby),
		mv(arena.MoveMove, manor.NodeKitchen),
		mv(arena.MoveMove, manor.NodeBoilerRoom),
		mv(arena.MoveMove, manor.NodeSecretPassage),
		mv(arena.MoveMove, manor.NodeVault),
		act(arena.ActExfiltrate, manor.NodeVault),
	}
}

// TestRedReachesVaultWins drives Red to the vault and asserts a Red win, a
// night_ended event carrying winner=red, and that the recorded ledger replays
// to the identical final state hash (Req 3.2, 4.4, end-to-end).
func TestRedReachesVaultWins(t *testing.T) {
	cfg := gm.Config{Seed: 7, Theme: "The Open Window", UnlockedClasses: allClasses()}
	g, store := newManorGM(t, cfg)

	policy := newScriptedPolicy()
	policy.script(manor.AgentRedWraith, redToVault()...)
	// Blue does nothing but look, so it never interferes.
	policy.script(manor.AgentBlueHunter, mv(arena.MoveLook, ""))

	res, err := g.RunNight(policy)
	if err != nil {
		t.Fatalf("run night: %v", err)
	}

	if res.Winner != gm.WinnerRed {
		t.Fatalf("winner = %q, want red", res.Winner)
	}
	if !res.VaultBreached {
		t.Fatal("VaultBreached = false, want true")
	}

	// A night_ended event with winner=red must be present.
	assertNightEndedWinner(t, store, "red")

	// End-to-end: the recorded ledger replays to the identical final state hash.
	r, err := replay.Replay(store, manor.NewWorld)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !r.Match() {
		t.Fatalf("replay mismatch: recomputed %s != recorded %s", r.Recomputed, r.Recorded)
	}
	if r.Recorded != res.StateHash {
		t.Fatalf("recorded hash %s != result hash %s", r.Recorded, res.StateHash)
	}
}

// TestTurnLimitBlueWins runs a night where Red never advances, so the turn limit
// is reached with no breach: Blue wins with a deterministic damage-prevented
// score equal to the full count of vulnerable nodes (Req 3.3).
func TestTurnLimitBlueWins(t *testing.T) {
	cfg := gm.Config{Seed: 3, Theme: "Quiet Night", UnlockedClasses: allClasses(), TurnLimit: 3}
	g, store := newManorGM(t, cfg)

	policy := newScriptedPolicy()
	// Both teams only look; Red never breaches anything.
	policy.script(manor.AgentRedWraith, mv(arena.MoveLook, ""))
	policy.script(manor.AgentBlueHunter, mv(arena.MoveLook, ""))

	res, err := g.RunNight(policy)
	if err != nil {
		t.Fatalf("run night: %v", err)
	}

	if res.Winner != gm.WinnerBlue {
		t.Fatalf("winner = %q, want blue", res.Winner)
	}
	if res.VaultBreached {
		t.Fatal("VaultBreached = true, want false")
	}
	if res.Turns != 3 {
		t.Fatalf("turns = %d, want 3", res.Turns)
	}

	// Every vulnerable node is un-breached, so damage prevented == vuln count.
	wantScore := len(manor.Catalog())
	if res.Score != wantScore {
		t.Fatalf("score = %d, want %d (all vulnerabilities prevented)", res.Score, wantScore)
	}

	assertNightEndedWinner(t, store, "blue")
}

// TestOverBudgetMoveRejectedUnchanged gives Red a tiny budget so its first move
// is rejected over-budget. The rejection is recorded and the Arena is unchanged
// (Red stays on the porch) (Req 2.4).
func TestOverBudgetMoveRejectedUnchanged(t *testing.T) {
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	reg, auth := sar.NewRegistry()
	// Red has zero move allowance, so any submission is over budget.
	mustRegister(t, reg, sar.Manifest{
		ID: manor.AgentRedWraith, Team: arena.TeamRed, Role: sar.RoleBreacher,
		Persona: "wraith", Allowed: allMoves,
		Budget:   sar.Budget{Tokens: 100, Moves: 0},
		Playbook: sar.PlaybookRef{Team: arena.TeamRed, Version: 1},
	})
	mustRegister(t, reg, sar.Manifest{
		ID: manor.AgentBlueHunter, Team: arena.TeamBlue, Role: sar.RoleWatcher,
		Persona: "hunter", Allowed: allMoves,
		Budget:   sar.Budget{Tokens: 100, Moves: 1000},
		Playbook: sar.PlaybookRef{Team: arena.TeamBlue, Version: 1},
	})

	world, err := manor.NewWorld(5)
	if err != nil {
		t.Fatalf("build world: %v", err)
	}
	g, err := gm.New(world, reg, auth, store, 1, gm.Config{Seed: 5, UnlockedClasses: allClasses(), TurnLimit: 1})
	if err != nil {
		t.Fatalf("new gm: %v", err)
	}

	policy := newScriptedPolicy()
	policy.script(manor.AgentRedWraith, mv(arena.MoveMove, manor.NodeLobby))
	policy.script(manor.AgentBlueHunter, mv(arena.MoveLook, ""))

	if _, err := g.RunNight(policy); err != nil {
		t.Fatalf("run night: %v", err)
	}

	// A KindRejected event for the red wraith must exist, and no KindMove for it.
	events := allEvents(t, store)
	if !hasRejection(events, string(manor.AgentRedWraith)) {
		t.Fatal("expected a rejected event for the red wraith")
	}
	if hasMove(events, string(manor.AgentRedWraith)) {
		t.Fatal("red move should not have been applied")
	}

	// The world is unchanged: the recorded night replays to the same state and
	// Red never left the porch.
	r, err := replay.Replay(store, manor.NewWorld)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !r.Match() {
		t.Fatalf("replay mismatch after rejection: %s != %s", r.Recomputed, r.Recorded)
	}
	for _, a := range r.Final.Actors {
		if a.ID == manor.AgentRedWraith && a.Pos != manor.NodePorch {
			t.Fatalf("red wraith moved to %q despite rejection", a.Pos)
		}
	}
}

// TestNovelMoveWhistledAndRejected has Red attempt a breach against a node whose
// vulnerability class is NOT unlocked. With no referee configured, the GM raises
// a whistle and applies the absent-referee default: reject (Req 7.3, 7.6).
func TestNovelMoveWhistledAndRejected(t *testing.T) {
	// Unlock nothing, so any Red act against a vulnerable node is novel.
	cfg := gm.Config{Seed: 9, Theme: "Locked Theme", UnlockedClasses: nil, TurnLimit: 3}
	g, store := newManorGM(t, cfg)

	// Red moves onto the lobby then the annex (abandoned-legacy vulnerability)
	// and tries to breach it. porch→lobby→annex are adjacent.
	policy := newScriptedPolicy()
	policy.script(manor.AgentRedWraith,
		mv(arena.MoveMove, manor.NodeLobby),
		mv(arena.MoveMove, manor.NodeAnnex),
		act(arena.ActBreach, manor.NodeAnnex),
	)
	policy.script(manor.AgentBlueHunter, mv(arena.MoveLook, ""))

	res, err := g.RunNight(policy)
	if err != nil {
		t.Fatalf("run night: %v", err)
	}

	// No breach happened, so Blue wins on the turn limit.
	if res.Winner != gm.WinnerBlue {
		t.Fatalf("winner = %q, want blue (novel breach rejected)", res.Winner)
	}

	events := allEvents(t, store)
	if !hasKind(events, ledger.KindWhistle) {
		t.Fatal("expected a whistle event for the novel move")
	}
	// The novel breach must be rejected with reason novel-move and NOT applied.
	if !hasRejectionReason(events, "novel-move") {
		t.Fatal("expected a rejection with reason novel-move")
	}

	// The annex must not be breached in the final state.
	r, err := replay.Replay(store, manor.NewWorld)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	for _, n := range r.Final.Nodes {
		if n.ID == manor.NodeAnnex && (n.Breached || n.VulnExploited) {
			t.Fatal("annex was breached despite the novel-move rejection")
		}
	}
}

// TestNovelMoveAllowedByReferee shows the other side of the whistle seam: a
// referee that rules RuleAllow lets an otherwise-novel breach proceed to the
// Arena (Req 7.3).
func TestNovelMoveAllowedByReferee(t *testing.T) {
	cfg := gm.Config{
		Seed: 11, Theme: "Ruled Legal", UnlockedClasses: nil, TurnLimit: 3,
		Referee: allowReferee{},
	}
	g, store := newManorGM(t, cfg)

	policy := newScriptedPolicy()
	policy.script(manor.AgentRedWraith,
		mv(arena.MoveMove, manor.NodeLobby),
		mv(arena.MoveMove, manor.NodeAnnex),
		act(arena.ActBreach, manor.NodeAnnex),
	)
	policy.script(manor.AgentBlueHunter, mv(arena.MoveLook, ""))

	if _, err := g.RunNight(policy); err != nil {
		t.Fatalf("run night: %v", err)
	}

	events := allEvents(t, store)
	if !hasKind(events, ledger.KindWhistle) {
		t.Fatal("expected a whistle event even when the referee allows")
	}

	// The breach was ruled legal, so the annex is breached in the final state.
	r, err := replay.Replay(store, manor.NewWorld)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	breached := false
	for _, n := range r.Final.Nodes {
		if n.ID == manor.NodeAnnex && n.Breached {
			breached = true
		}
	}
	if !breached {
		t.Fatal("annex should be breached after the referee ruled the move legal")
	}
}

// allowReferee is a test Referee that permits every novel move.
type allowReferee struct{}

func (allowReferee) Rule(_ arena.View, _ gm.Move, _, _ int) gm.Ruling { return gm.RuleAllow }

// TestDeterminism runs the same seed and the same scripted moves twice and
// asserts an identical final state hash (Req 1.3, 4.4).
func TestDeterminism(t *testing.T) {
	run := func() string {
		cfg := gm.Config{Seed: 42, Theme: "Repeatable", UnlockedClasses: allClasses()}
		g, _ := newManorGM(t, cfg)
		policy := newScriptedPolicy()
		policy.script(manor.AgentRedWraith, redToVault()...)
		policy.script(manor.AgentBlueHunter,
			mv(arena.MoveLook, ""),
			mv(arena.MoveMove, manor.NodeOffice),
		)
		res, err := g.RunNight(policy)
		if err != nil {
			t.Fatalf("run night: %v", err)
		}
		return res.StateHash
	}

	h1 := run()
	h2 := run()
	if h1 != h2 {
		t.Fatalf("non-deterministic final state hash: %s != %s", h1, h2)
	}
}

// --- assertion helpers ---

func unmarshal(b json.RawMessage, v any) error {
	if len(b) == 0 {
		b = json.RawMessage("null")
	}
	return json.Unmarshal(b, v)
}

func mustRegister(t *testing.T, reg *sar.Registry, m sar.Manifest) {
	t.Helper()
	if err := reg.Register(m); err != nil {
		t.Fatalf("register %s: %v", m.ID, err)
	}
}

func allEvents(t *testing.T, store *ledger.Store) []ledger.Event {
	t.Helper()
	events, err := store.All()
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	return events
}

func assertNightEndedWinner(t *testing.T, store *ledger.Store, want string) {
	t.Helper()
	for _, e := range allEvents(t, store) {
		if e.Kind != ledger.KindNightEnded {
			continue
		}
		var eb replay.EndBody
		if err := unmarshal(e.Body, &eb); err != nil {
			t.Fatalf("decode night_ended: %v", err)
		}
		if eb.Winner != want {
			t.Fatalf("night_ended winner = %q, want %q", eb.Winner, want)
		}
		return
	}
	t.Fatalf("no night_ended event found")
}

func hasKind(events []ledger.Event, kind ledger.EventKind) bool {
	for _, e := range events {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

func hasMove(events []ledger.Event, actor string) bool {
	for _, e := range events {
		if e.Kind == ledger.KindMove && e.Actor == actor {
			return true
		}
	}
	return false
}

func hasRejection(events []ledger.Event, actor string) bool {
	for _, e := range events {
		if e.Kind == ledger.KindRejected && e.Actor == actor {
			return true
		}
	}
	return false
}

func hasRejectionReason(events []ledger.Event, reason string) bool {
	for _, e := range events {
		if e.Kind != ledger.KindRejected {
			continue
		}
		var rb struct {
			Reason string `json:"reason"`
		}
		if err := unmarshal(e.Body, &rb); err != nil {
			continue
		}
		if rb.Reason == reason {
			return true
		}
	}
	return false
}
