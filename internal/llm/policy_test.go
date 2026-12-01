package llm_test

import (
	"testing"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/llm"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/replay"
	"ward-and-wraith/internal/sar"
)

// decideN runs a policy against a fresh manor Red/Blue view for N turns,
// collecting the chosen moves. It resolves each move against a live world so the
// view the policy sees evolves turn to turn, exactly as the GM would present it.
// It returns the move sequence for the named agent.
func decideN(t *testing.T, p *llm.Policy, team arena.Team, agent arena.AgentID, turns int) []arena.Move {
	t.Helper()
	w, err := manor.NewWorld(1)
	if err != nil {
		t.Fatalf("world: %v", err)
	}
	var moves []arena.Move
	for turn := 1; turn <= turns; turn++ {
		view := w.ViewFor(team)
		dec, err := p.Decide(view, agent, 1, turn)
		if err != nil {
			t.Fatalf("decide: %v", err)
		}
		mv := dec.Move
		mv.Actor = agent
		moves = append(moves, mv)
		// Apply to advance the world (ignore rejections — the policy may probe a
		// non-adjacent node; the sequence is what we assert on).
		_, _ = w.Apply(mv)
	}
	return moves
}

// sig renders a move sequence as a compact signature for comparison.
func sig(moves []arena.Move) string {
	s := ""
	for _, m := range moves {
		s += string(m.Type)
		if m.Type == arena.MoveAct {
			s += ":" + string(m.Kind)
		}
		s += "|"
	}
	return s
}

// TestPoliciesDeterministic asserts each personality yields an identical move
// sequence on repeated runs with the same seed and inputs.
func TestPoliciesDeterministic(t *testing.T) {
	for _, pers := range []llm.Personality{llm.Naive, llm.Greedy, llm.Cautious} {
		p1 := llm.NewPolicy(pers, arena.TeamRed, 5)
		p2 := llm.NewPolicy(pers, arena.TeamRed, 5)
		a := decideN(t, p1, arena.TeamRed, manor.AgentRedWraith, 8)
		b := decideN(t, p2, arena.TeamRed, manor.AgentRedWraith, 8)
		if sig(a) != sig(b) {
			t.Fatalf("%s not deterministic:\n a=%s\n b=%s", pers, sig(a), sig(b))
		}
	}
}

// TestPoliciesDistinct asserts the three personalities produce visibly
// different Red move sequences from the same starting position, so they are
// genuinely distinct strategies (needed for Elo divergence later).
func TestPoliciesDistinct(t *testing.T) {
	naive := sig(decideN(t, llm.NewPolicy(llm.Naive, arena.TeamRed, 5), arena.TeamRed, manor.AgentRedWraith, 8))
	greedy := sig(decideN(t, llm.NewPolicy(llm.Greedy, arena.TeamRed, 5), arena.TeamRed, manor.AgentRedWraith, 8))
	cautious := sig(decideN(t, llm.NewPolicy(llm.Cautious, arena.TeamRed, 5), arena.TeamRed, manor.AgentRedWraith, 8))

	if naive == greedy || naive == cautious || greedy == cautious {
		t.Fatalf("personalities not distinct:\n naive=%s\n greedy=%s\n cautious=%s", naive, greedy, cautious)
	}
}

// TestGreedyRedHeadsForVault asserts the greedy Red policy drives toward the
// vault: its first step off the porch is toward the lobby (the only exit) and,
// given enough turns, it reaches the vault and attempts exfiltration.
func TestGreedyRedHeadsForVault(t *testing.T) {
	moves := decideN(t, llm.NewPolicy(llm.Greedy, arena.TeamRed, 1), arena.TeamRed, manor.AgentRedWraith, 10)

	if moves[0].Type != arena.MoveMove || moves[0].Target != manor.NodeLobby {
		t.Fatalf("greedy first move = %v, want move->lobby", moves[0])
	}
	// Somewhere in the sequence it should attempt to exfiltrate the vault.
	sawExfil := false
	for _, m := range moves {
		if m.Type == arena.MoveAct && m.Kind == arena.ActExfiltrate {
			sawExfil = true
		}
	}
	if !sawExfil {
		t.Fatalf("greedy never attempted exfiltration in 10 turns: %s", sig(moves))
	}
}

// TestCautiousRedProbesBeforeAdvancing asserts the cautious Red policy spends
// turns probing (its signature) rather than beelining.
func TestCautiousRedProbesBeforeAdvancing(t *testing.T) {
	moves := decideN(t, llm.NewPolicy(llm.Cautious, arena.TeamRed, 1), arena.TeamRed, manor.AgentRedWraith, 8)
	sawProbe := false
	for _, m := range moves {
		if m.Type == arena.MoveProbe {
			sawProbe = true
		}
	}
	if !sawProbe {
		t.Fatalf("cautious red never probed: %s", sig(moves))
	}
}

// TestCautiousBlueTraps asserts the cautious Blue policy sets traps — its
// defensive signature move. Blue starts under fog with its own node unrevealed,
// so its very first move is a look to orient; once the node is revealed it traps
// it. The test therefore asserts a trap appears early in the sequence rather
// than literally on turn 1 (which the fog of war rules out).
func TestCautiousBlueTraps(t *testing.T) {
	moves := decideN(t, llm.NewPolicy(llm.Cautious, arena.TeamBlue, 1), arena.TeamBlue, manor.AgentBlueHunter, 4)
	if moves[0].Type != arena.MoveLook {
		t.Fatalf("cautious blue first move = %v, want look (node unrevealed under fog)", moves[0])
	}
	sawTrap := false
	for _, m := range moves {
		if m.Type == arena.MoveAct && m.Kind == arena.ActTrap {
			sawTrap = true
		}
	}
	if !sawTrap {
		t.Fatalf("cautious blue never set a trap: %s", sig(moves))
	}
}

// --- GM integration: mock policies drive a whole night deterministically ---

// teamPolicy routes each agent to the mock policy for its team, so one gm.Policy
// can run a full two-team night on mock personalities.
type teamPolicy struct {
	red  *llm.Policy
	blue *llm.Policy
}

func (tp teamPolicy) Decide(view arena.View, id arena.AgentID, night, turn int) (gm.Decision, error) {
	switch id {
	case manor.AgentRedWraith:
		return tp.red.Decide(view, id, night, turn)
	case manor.AgentBlueHunter:
		return tp.blue.Decide(view, id, night, turn)
	default:
		return gm.Decision{TimedOut: true}, nil
	}
}

// runMockNight builds a GM over the real manor with the two default agents and
// runs a night driven by the given personalities. It returns the result and the
// store for replay assertions.
func runMockNight(t *testing.T, redP, blueP llm.Personality, seed int64, limit int) (gm.Result, *ledger.Store) {
	t.Helper()
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	reg, auth := sar.NewRegistry()
	all := []arena.MoveType{arena.MoveLook, arena.MoveMove, arena.MoveProbe, arena.MoveAct, arena.MoveReport}
	mustReg := func(m sar.Manifest) {
		if err := reg.Register(m); err != nil {
			t.Fatalf("register %s: %v", m.ID, err)
		}
	}
	mustReg(sar.Manifest{
		ID: manor.AgentRedWraith, Team: arena.TeamRed, Role: sar.RoleBreacher,
		Persona: "wraith", Allowed: all,
		Budget:   sar.Budget{Tokens: 100000, Moves: 1000},
		Playbook: sar.PlaybookRef{Team: arena.TeamRed, Version: 1},
	})
	mustReg(sar.Manifest{
		ID: manor.AgentBlueHunter, Team: arena.TeamBlue, Role: sar.RoleResponder,
		Persona: "hunter", Allowed: all,
		Budget:   sar.Budget{Tokens: 100000, Moves: 1000},
		Playbook: sar.PlaybookRef{Team: arena.TeamBlue, Version: 1},
	})

	world, err := manor.NewWorld(seed)
	if err != nil {
		t.Fatalf("world: %v", err)
	}

	cfg := gm.Config{Seed: seed, Theme: "Mock Night", UnlockedClasses: allManorClasses(), TurnLimit: limit}
	g, err := gm.New(world, reg, auth, store, 1, cfg)
	if err != nil {
		t.Fatalf("new gm: %v", err)
	}

	tp := teamPolicy{
		red:  llm.NewPolicy(redP, arena.TeamRed, seed),
		blue: llm.NewPolicy(blueP, arena.TeamBlue, seed),
	}
	res, err := g.RunNight(tp)
	if err != nil {
		t.Fatalf("run night: %v", err)
	}
	return res, store
}

// allManorClasses returns every vulnerability class in the manor catalog, so
// novelty never fires in these integration tests.
func allManorClasses() []string {
	seen := map[string]struct{}{}
	var out []string
	for _, v := range manor.Catalog() {
		if _, ok := seen[v.Class]; ok {
			continue
		}
		seen[v.Class] = struct{}{}
		out = append(out, v.Class)
	}
	return out
}

// TestGreedyRedWinsNight runs a greedy Red against a cautious Blue over the full
// manor. Greedy Red beelines and exfiltrates the vault, so Red wins, and the
// recorded ledger replays to the identical final state hash (Req 3.2, 4.4,
// end-to-end via the mock policies — Req 10.1).
func TestGreedyRedWinsNight(t *testing.T) {
	res, store := runMockNight(t, llm.Greedy, llm.Cautious, 7, gm.DefaultTurnLimit)

	if res.Winner != gm.WinnerRed {
		t.Fatalf("winner = %q, want red (greedy should breach the vault)", res.Winner)
	}
	if !res.VaultBreached {
		t.Fatal("VaultBreached = false, want true")
	}

	r, err := replay.Replay(store, manor.NewWorld)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !r.Match() {
		t.Fatalf("replay mismatch: %s != %s", r.Recomputed, r.Recorded)
	}
	if r.Recorded != res.StateHash {
		t.Fatalf("recorded hash %s != result hash %s", r.Recorded, res.StateHash)
	}
}

// TestNightDeterministic runs the same personalities and seed twice and asserts
// an identical final state hash — the mock policies are what let the whole night
// be reproducible offline (Req 10.1, 1.3).
func TestNightDeterministic(t *testing.T) {
	r1, _ := runMockNight(t, llm.Greedy, llm.Cautious, 42, gm.DefaultTurnLimit)
	r2, _ := runMockNight(t, llm.Greedy, llm.Cautious, 42, gm.DefaultTurnLimit)
	if r1.StateHash != r2.StateHash {
		t.Fatalf("non-deterministic night: %s != %s", r1.StateHash, r2.StateHash)
	}
}

// TestCautiousRedIsSlowerThanGreedy contrasts the personalities at the night
// level: a cautious Red that only probes and inches forward should NOT breach
// the vault within a tight turn limit that greedy Red clears. This is the
// behavioural split Elo later rewards.
func TestCautiousRedIsSlowerThanGreedy(t *testing.T) {
	// Six turns is enough for greedy Red to reach the vault
	// (porch→lobby→kitchen→boiler→passage→vault then exfiltrate), but cautious
	// Red spends half its turns probing and should not make it.
	greedy, _ := runMockNight(t, llm.Greedy, llm.Naive, 3, 6)
	cautious, _ := runMockNight(t, llm.Cautious, llm.Naive, 3, 6)

	if greedy.Winner != gm.WinnerRed {
		t.Fatalf("greedy red winner = %q, want red within 6 turns", greedy.Winner)
	}
	if cautious.Winner != gm.WinnerBlue {
		t.Fatalf("cautious red winner = %q, want blue (too slow to breach in 6 turns)", cautious.Winner)
	}
}
