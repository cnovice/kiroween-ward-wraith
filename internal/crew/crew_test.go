package crew_test

import (
	"os"
	"path/filepath"
	"testing"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/crew"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/replay"
	"ward-and-wraith/internal/sar"
)

// mcpTools is the closed set of the five Arena MCP tools. Req 3.4 requires every
// agent's Allowed set to be a subset of exactly these.
var mcpTools = map[arena.MoveType]struct{}{
	arena.MoveLook:   {},
	arena.MoveMove:   {},
	arena.MoveProbe:  {},
	arena.MoveAct:    {},
	arena.MoveReport: {},
}

// TestRedCrewRoster asserts the Red roster is exactly three complete manifests
// with the expected ids, team and roles (Req 2.1).
func TestRedCrewRoster(t *testing.T) {
	red := crew.RedCrew()
	if len(red) != 3 {
		t.Fatalf("RedCrew len = %d, want 3", len(red))
	}
	want := map[arena.AgentID]sar.Role{
		crew.AgentRedScout:     sar.RoleScout,
		crew.AgentRedBreacher:  sar.RoleBreacher,
		crew.AgentRedPersister: sar.RolePersister,
	}
	for _, m := range red {
		role, ok := want[m.ID]
		if !ok {
			t.Fatalf("unexpected red agent %q", m.ID)
		}
		if m.Team != arena.TeamRed {
			t.Errorf("%s team = %q, want red", m.ID, m.Team)
		}
		if m.Role != role {
			t.Errorf("%s role = %q, want %q", m.ID, m.Role, role)
		}
		delete(want, m.ID)
	}
	if len(want) != 0 {
		t.Fatalf("missing red agents: %v", want)
	}
}

// TestBlueCrewRoster asserts the Blue roster is exactly three complete manifests
// with the expected ids, team and roles (Req 2.1).
func TestBlueCrewRoster(t *testing.T) {
	blue := crew.BlueCrew()
	if len(blue) != 3 {
		t.Fatalf("BlueCrew len = %d, want 3", len(blue))
	}
	want := map[arena.AgentID]sar.Role{
		crew.AgentBlueWatcher:   sar.RoleWatcher,
		crew.AgentBlueAnalyst:   sar.RoleAnalyst,
		crew.AgentBlueResponder: sar.RoleResponder,
	}
	for _, m := range blue {
		role, ok := want[m.ID]
		if !ok {
			t.Fatalf("unexpected blue agent %q", m.ID)
		}
		if m.Team != arena.TeamBlue {
			t.Errorf("%s team = %q, want blue", m.ID, m.Team)
		}
		if m.Role != role {
			t.Errorf("%s role = %q, want %q", m.ID, m.Role, role)
		}
		delete(want, m.ID)
	}
	if len(want) != 0 {
		t.Fatalf("missing blue agents: %v", want)
	}
}

// TestCrewManifestsRegister asserts every one of the six manifests passes SAR
// validation by registering the full roster into a fresh registry with no error
// (Req 2.1). It also confirms RegisterAll admits exactly six agents.
func TestCrewManifestsRegister(t *testing.T) {
	// Each manifest registers individually.
	for _, m := range crew.All() {
		reg, _ := sar.NewRegistry()
		if err := reg.Register(m); err != nil {
			t.Fatalf("manifest %q failed validation: %v", m.ID, err)
		}
	}

	// RegisterAll admits all six into one registry.
	reg, _ := sar.NewRegistry()
	if err := crew.RegisterAll(reg); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	if got := reg.Len(); got != 6 {
		t.Fatalf("registered %d agents, want 6", got)
	}
}

// TestAllowedSetsAreMCPSubset asserts every agent's Allowed set is a non-empty
// subset of the five MCP tools and contains no duplicates (Req 3.4).
func TestAllowedSetsAreMCPSubset(t *testing.T) {
	for _, m := range crew.All() {
		if len(m.Allowed) == 0 {
			t.Errorf("%s has empty Allowed set", m.ID)
		}
		seen := map[arena.MoveType]struct{}{}
		for _, mt := range m.Allowed {
			if _, ok := mcpTools[mt]; !ok {
				t.Errorf("%s allows %q which is not one of the five MCP tools", m.ID, mt)
			}
			if _, dup := seen[mt]; dup {
				t.Errorf("%s allows %q more than once", m.ID, mt)
			}
			seen[mt] = struct{}{}
		}
		// Every role must at least be able to look, move and report.
		for _, base := range []arena.MoveType{arena.MoveLook, arena.MoveMove, arena.MoveReport} {
			if _, ok := seen[base]; !ok {
				t.Errorf("%s is missing base move %q", m.ID, base)
			}
		}
	}
}

// TestRoleAllowedSets pins the per-role Allowed sets so a future edit that widens
// a role's permissions is caught. Scouts/watchers/analysts never act; breachers,
// persisters and responders do.
func TestRoleAllowedSets(t *testing.T) {
	has := func(m sar.Manifest, mt arena.MoveType) bool {
		for _, a := range m.Allowed {
			if a == mt {
				return true
			}
		}
		return false
	}
	byID := map[arena.AgentID]sar.Manifest{}
	for _, m := range crew.All() {
		byID[m.ID] = m
	}

	// Roles that must be able to act.
	for _, id := range []arena.AgentID{crew.AgentRedBreacher, crew.AgentRedPersister, crew.AgentBlueResponder} {
		if !has(byID[id], arena.MoveAct) {
			t.Errorf("%s should be allowed to act", id)
		}
	}
	// Roles that must NOT be able to act (they observe, they do not force).
	for _, id := range []arena.AgentID{crew.AgentRedScout, crew.AgentBlueWatcher, crew.AgentBlueAnalyst} {
		if has(byID[id], arena.MoveAct) {
			t.Errorf("%s should not be allowed to act", id)
		}
	}
	// Every role probes (all roles can look/move/report; probe is the role
	// vocabulary each of these adds).
	for id, m := range byID {
		if !has(m, arena.MoveProbe) {
			t.Errorf("%s should be allowed to probe", id)
		}
	}
}

// TestPersonalityMapping asserts each role is mapped to the intended mock
// personality so a night can be driven offline.
func TestPersonalityMapping(t *testing.T) {
	want := map[arena.AgentID]string{
		crew.AgentRedScout:      "naive",
		crew.AgentRedBreacher:   "greedy",
		crew.AgentRedPersister:  "cautious",
		crew.AgentBlueWatcher:   "naive",
		crew.AgentBlueAnalyst:   "naive",
		crew.AgentBlueResponder: "cautious",
	}
	for id, wantP := range want {
		got, ok := crew.PersonalityFor(id)
		if !ok {
			t.Errorf("no personality for %s", id)
			continue
		}
		if string(got) != wantP {
			t.Errorf("%s personality = %q, want %q", id, got, wantP)
		}
	}
	if _, ok := crew.PersonalityFor("not-a-crew-agent"); ok {
		t.Errorf("PersonalityFor reported a personality for an unknown agent")
	}
}

// --- full 3v3 night on the mock, plus replay ---

// allManorClasses returns every vulnerability class so novelty never fires.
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

// crewWorld builds a Localhost Manor world holding the full six-agent roster at
// their starting positions, using the manor map with crew.StartingActors.
func crewWorld(t *testing.T, seed int64) *arena.World {
	t.Helper()
	nodes, vulns := manor.Map()
	w, err := arena.NewWorld(seed, nodes, crew.StartingActors(manor.NodePorch, manor.NodeServerRoom), vulns)
	if err != nil {
		t.Fatalf("build crew world: %v", err)
	}
	return w
}

// runCrewNight registers the full roster, builds a GM over a crew-populated
// manor world, and runs a night driven by the crew mock policy. It returns the
// result and the ledger store for replay.
func runCrewNight(t *testing.T, seed int64, limit int) (gm.Result, *ledger.Store) {
	t.Helper()
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	reg, auth := sar.NewRegistry()
	if err := crew.RegisterAll(reg); err != nil {
		t.Fatalf("register crew: %v", err)
	}

	world := crewWorld(t, seed)
	cfg := gm.Config{Seed: seed, Theme: "The First Haunting", UnlockedClasses: allManorClasses(), TurnLimit: limit}
	g, err := gm.New(world, reg, auth, store, 1, cfg)
	if err != nil {
		t.Fatalf("new gm: %v", err)
	}

	res, err := g.RunNight(crew.NewMockPolicy(seed))
	if err != nil {
		t.Fatalf("run night: %v", err)
	}
	return res, store
}

// crewReplayWorld rebuilds the crew-populated world for a given seed. Its
// signature matches replay.WorldFactory so it wires straight into Replay.
func crewReplayWorld(seed int64) (*arena.World, error) {
	nodes, vulns := manor.Map()
	return arena.NewWorld(seed, nodes, crew.StartingActors(manor.NodePorch, manor.NodeServerRoom), vulns)
}

// TestFullCrewNightRuns asserts the crew mock policy drives a complete 3v3 manor
// night without error and that the recorded ledger replays to the identical
// final state hash (Req 10.1, 2.1, 3.4 end-to-end).
func TestFullCrewNightRuns(t *testing.T) {
	res, store := runCrewNight(t, 7, gm.DefaultTurnLimit)

	if res.StateHash == "" {
		t.Fatal("empty state hash")
	}
	if res.Winner != gm.WinnerRed && res.Winner != gm.WinnerBlue {
		t.Fatalf("unexpected winner %q", res.Winner)
	}

	r, err := replay.Replay(store, crewReplayWorld)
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

// TestFullCrewNightDeterministic asserts the same seed produces the identical
// final state hash twice — the whole 3v3 night is reproducible offline.
func TestFullCrewNightDeterministic(t *testing.T) {
	r1, _ := runCrewNight(t, 42, gm.DefaultTurnLimit)
	r2, _ := runCrewNight(t, 42, gm.DefaultTurnLimit)
	if r1.StateHash != r2.StateHash {
		t.Fatalf("non-deterministic crew night: %s != %s", r1.StateHash, r2.StateHash)
	}
}

// TestCrewRedBreachesVault asserts the greedy Breacher drives the Red crew to
// the vault within a full night, so the 3v3 roster actually plays the attack
// through to the win condition.
func TestCrewRedBreachesVault(t *testing.T) {
	res, _ := runCrewNight(t, 7, gm.DefaultTurnLimit)
	if res.Winner != gm.WinnerRed || !res.VaultBreached {
		t.Fatalf("crew red did not breach the vault: winner=%q breached=%v", res.Winner, res.VaultBreached)
	}
}

// --- playbook files ---

// repoRoot returns the repository root relative to the test's working directory.
// Tests run in the package directory (internal/crew), so the repo root is two
// levels up.
func repoRoot() string {
	return filepath.Join("..", "..")
}

// TestPlaybookFilesExistAndParse asserts both v1 playbook files exist, parse
// their front matter, carry the expected keys, and have a non-empty body.
func TestPlaybookFilesExistAndParse(t *testing.T) {
	cases := []struct {
		path string
		team string
	}{
		{filepath.Join(repoRoot(), "playbooks", "red", "v1.md"), "red"},
		{filepath.Join(repoRoot(), "playbooks", "blue", "v1.md"), "blue"},
	}
	for _, c := range cases {
		pb, err := crew.ParsePlaybook(c.path)
		if err != nil {
			t.Fatalf("parse %s: %v", c.path, err)
		}
		if pb.Team != c.team {
			t.Errorf("%s team = %q, want %q", c.path, pb.Team, c.team)
		}
		if pb.Version != 1 {
			t.Errorf("%s version = %d, want 1", c.path, pb.Version)
		}
		// v1 has no ancestor: parent is empty or "none".
		if pb.Parent != "" && pb.Parent != "none" {
			t.Errorf("%s parent = %q, want none/empty for v1", c.path, pb.Parent)
		}
		if pb.CreatedNight != 0 && pb.CreatedNight != 1 {
			t.Errorf("%s created_night = %d, want 0 or 1 for v1", c.path, pb.CreatedNight)
		}
		if len(pb.Body) == 0 {
			t.Errorf("%s has empty body", c.path)
		}
	}
}

// --- front-matter parser unit tests ---

// TestParsePlaybookRejectsMalformed asserts the reader rejects content without a
// front-matter fence and content missing required keys, and never panics.
func TestParsePlaybookRejectsMalformed(t *testing.T) {
	writeTmp := func(name, content string) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatalf("write tmp: %v", err)
		}
		return p
	}

	// No fence.
	if _, err := crew.ParsePlaybook(writeTmp("nofence.md", "# just a body\n")); err == nil {
		t.Error("expected error for missing front-matter fence")
	}
	// Missing a required key (no created_night).
	missing := "---\nteam: red\nversion: 1\nparent: none\n---\nbody here\n"
	if _, err := crew.ParsePlaybook(writeTmp("missingkey.md", missing)); err == nil {
		t.Error("expected error for missing created_night key")
	}
	// Empty body.
	emptyBody := "---\nteam: red\nversion: 1\nparent: none\ncreated_night: 0\n---\n\n"
	if _, err := crew.ParsePlaybook(writeTmp("emptybody.md", emptyBody)); err == nil {
		t.Error("expected error for empty body")
	}
	// Well-formed parses.
	good := "---\nteam: blue\nversion: 2\nparent: v1\ncreated_night: 3\n---\nreal strategy\n"
	pb, err := crew.ParsePlaybook(writeTmp("good.md", good))
	if err != nil {
		t.Fatalf("good playbook failed to parse: %v", err)
	}
	if pb.Team != "blue" || pb.Version != 2 || pb.Parent != "v1" || pb.CreatedNight != 3 || pb.Body != "real strategy" {
		t.Errorf("parsed unexpected: %+v", pb)
	}
}
