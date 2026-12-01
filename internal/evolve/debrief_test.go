package evolve

import (
	"encoding/json"
	"reflect"
	"testing"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
)

// teamOfRoster is a simple explicit resolver used by the tests: it maps a known
// roster of agent ids to teams. It is intentionally a lookup table (not a
// prefix parse) to exercise Debrief's "caller supplies the mapping" contract.
func teamOfRoster(roster map[arena.AgentID]arena.Team) TeamResolver {
	return func(id arena.AgentID) (arena.Team, bool) {
		t, ok := roster[id]
		return t, ok
	}
}

// mustAppend appends an event and fails the test on error.
func mustAppend(t *testing.T, s *ledger.Store, e ledger.Event) {
	t.Helper()
	if _, err := s.Append(e); err != nil {
		t.Fatalf("append %s: %v", e.Kind, err)
	}
}

// moveBody builds a KindMove body in the shape the GM records: move transport
// fields at the top level plus an "outcome" object.
func moveBody(t *testing.T, actor, mvType, target, kind string, changed []string, vaultBreached bool) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"actor":  actor,
		"type":   mvType,
		"target": target,
		"kind":   kind,
		"outcome": map[string]any{
			"accepted":       true,
			"reason":         "ok",
			"changed":        changed,
			"vault_breached": vaultBreached,
		},
	})
	if err != nil {
		t.Fatalf("marshal move body: %v", err)
	}
	return b
}

func rejectBody(t *testing.T, actor, mvType, reason string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"agent":  actor,
		"move":   mvType,
		"reason": reason,
	})
	if err != nil {
		t.Fatalf("marshal reject body: %v", err)
	}
	return b
}

func whistleBodyJSON(t *testing.T, agent, mvType, target string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"agent":  agent,
		"reason": "novel-move",
		"move":   map[string]any{"actor": agent, "type": mvType, "target": target},
	})
	if err != nil {
		t.Fatalf("marshal whistle body: %v", err)
	}
	return b
}

func endBody(t *testing.T, winner string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{"state_hash": "deadbeef", "winner": winner})
	if err != nil {
		t.Fatalf("marshal end body: %v", err)
	}
	return b
}

// buildNight writes a representative single-night ledger: a NightStarted, some
// red and blue moves (one red breach, one red vault exfiltration), a rejected
// red move, a whistle on a red move, and a NightEnded with red as winner.
func buildNight(t *testing.T) (*ledger.Store, TeamResolver) {
	t.Helper()
	s, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	roster := map[arena.AgentID]arena.Team{
		"red-1":  arena.TeamRed,
		"red-2":  arena.TeamRed,
		"blue-1": arena.TeamBlue,
		"blue-2": arena.TeamBlue,
	}

	mustAppend(t, s, ledger.Event{Night: 1, Turn: 0, Actor: "gm", Kind: ledger.KindNightStarted, Evidence: ledger.EvidenceMeasured, Body: json.RawMessage(`{"seed":42,"theme":"the-open-window"}`)})
	// Red: a plain move, a breach, then the vault exfiltration.
	mustAppend(t, s, ledger.Event{Night: 1, Turn: 1, Actor: "red-1", Kind: ledger.KindMove, Evidence: ledger.EvidenceMeasured, Body: moveBody(t, "red-1", "move", "annex", "", []string{"moved"}, false)})
	mustAppend(t, s, ledger.Event{Night: 1, Turn: 2, Actor: "red-1", Kind: ledger.KindMove, Evidence: ledger.EvidenceMeasured, Body: moveBody(t, "red-1", "act", "cellar", "breach", []string{"breached"}, false)})
	mustAppend(t, s, ledger.Event{Night: 1, Turn: 3, Actor: "red-1", Kind: ledger.KindMove, Evidence: ledger.EvidenceMeasured, Body: moveBody(t, "red-1", "act", "vault", "exfiltrate", []string{"exfiltrated"}, true)})
	// Blue: two moves (explore + trap), no breaches.
	mustAppend(t, s, ledger.Event{Night: 1, Turn: 1, Actor: "blue-1", Kind: ledger.KindMove, Evidence: ledger.EvidenceMeasured, Body: moveBody(t, "blue-1", "look", "", "", []string{"revealed"}, false)})
	mustAppend(t, s, ledger.Event{Night: 1, Turn: 2, Actor: "blue-2", Kind: ledger.KindMove, Evidence: ledger.EvidenceMeasured, Body: moveBody(t, "blue-2", "act", "cellar", "trap", []string{"trapped"}, false)})
	// A rejected red move and a rejected blue move with distinct reasons.
	mustAppend(t, s, ledger.Event{Night: 1, Turn: 2, Actor: "red-2", Kind: ledger.KindRejected, Evidence: ledger.EvidenceMeasured, Body: rejectBody(t, "red-2", "move", "not-adjacent")})
	mustAppend(t, s, ledger.Event{Night: 1, Turn: 3, Actor: "blue-1", Kind: ledger.KindRejected, Evidence: ledger.EvidenceMeasured, Body: rejectBody(t, "blue-1", "act", "no-vulnerability")})
	// A whistle on a novel red move.
	mustAppend(t, s, ledger.Event{Night: 1, Turn: 3, Actor: "gm", Kind: ledger.KindWhistle, Evidence: ledger.EvidenceInferred, Body: whistleBodyJSON(t, "red-2", "act", "mirror")})
	// Red wins the night.
	mustAppend(t, s, ledger.Event{Night: 1, Turn: 4, Actor: "gm", Kind: ledger.KindNightEnded, Evidence: ledger.EvidenceMeasured, Body: endBody(t, "red")})

	return s, teamOfRoster(roster)
}

func TestDebriefSummarizesBothTeams(t *testing.T) {
	s, teamOf := buildNight(t)

	d, err := Debrief(s, 1, teamOf)
	if err != nil {
		t.Fatalf("Debrief: %v", err)
	}

	if !d.HadWinner || d.Winner != arena.TeamRed {
		t.Fatalf("winner = %q (had=%v), want red", d.Winner, d.HadWinner)
	}

	red := d.For(arena.TeamRed)
	blue := d.For(arena.TeamBlue)

	// Wins/losses derived from the recorded winner.
	if red.Wins != 1 || red.Losses != 0 || !red.Won {
		t.Errorf("red win/loss = %d/%d won=%v, want 1/0 true", red.Wins, red.Losses, red.Won)
	}
	if blue.Wins != 0 || blue.Losses != 1 || blue.Won {
		t.Errorf("blue win/loss = %d/%d won=%v, want 0/1 false", blue.Wins, blue.Losses, blue.Won)
	}

	// Applied moves counted per team: red has 3 KindMove, blue has 2.
	if red.MovesApplied != 3 {
		t.Errorf("red MovesApplied = %d, want 3", red.MovesApplied)
	}
	if blue.MovesApplied != 2 {
		t.Errorf("blue MovesApplied = %d, want 2", blue.MovesApplied)
	}

	// Rejections captured with their reasons, attributed to the right team.
	if red.MovesRejected != 1 {
		t.Errorf("red MovesRejected = %d, want 1", red.MovesRejected)
	}
	if len(red.Rejections) != 1 || red.Rejections[0].Reason != "not-adjacent" || red.Rejections[0].Count != 1 {
		t.Errorf("red Rejections = %+v, want [{not-adjacent 1}]", red.Rejections)
	}
	if len(blue.Rejections) != 1 || blue.Rejections[0].Reason != "no-vulnerability" {
		t.Errorf("blue Rejections = %+v, want [{no-vulnerability 1}]", blue.Rejections)
	}

	// MovesAttempted = applied + rejected.
	if red.MovesAttempted != 4 {
		t.Errorf("red MovesAttempted = %d, want 4", red.MovesAttempted)
	}
	if blue.MovesAttempted != 3 {
		t.Errorf("blue MovesAttempted = %d, want 3", blue.MovesAttempted)
	}

	// Breaches: red achieved 1, blue suffered 1 (and achieved 0).
	if red.BreachesAchieved != 1 {
		t.Errorf("red BreachesAchieved = %d, want 1", red.BreachesAchieved)
	}
	if blue.BreachesAchieved != 0 {
		t.Errorf("blue BreachesAchieved = %d, want 0", blue.BreachesAchieved)
	}
	if blue.BreachesSuffered != 1 {
		t.Errorf("blue BreachesSuffered = %d, want 1", blue.BreachesSuffered)
	}

	// Vault exfiltration attributed to red only.
	if !red.VaultExfiltrated {
		t.Errorf("red VaultExfiltrated = false, want true")
	}
	if blue.VaultExfiltrated {
		t.Errorf("blue VaultExfiltrated = true, want false")
	}

	// Novel move whistled on red-2 counts for red, not blue.
	if red.NovelMoves != 1 {
		t.Errorf("red NovelMoves = %d, want 1", red.NovelMoves)
	}
	if blue.NovelMoves != 0 {
		t.Errorf("blue NovelMoves = %d, want 0", blue.NovelMoves)
	}
	if !reflect.DeepEqual(red.NovelMoveKinds, []string{"act"}) {
		t.Errorf("red NovelMoveKinds = %v, want [act]", red.NovelMoveKinds)
	}
}

func TestDebriefDeterministic(t *testing.T) {
	s, teamOf := buildNight(t)

	d1, err := Debrief(s, 1, teamOf)
	if err != nil {
		t.Fatalf("Debrief first: %v", err)
	}
	d2, err := Debrief(s, 1, teamOf)
	if err != nil {
		t.Fatalf("Debrief second: %v", err)
	}
	if !reflect.DeepEqual(d1, d2) {
		t.Fatalf("debriefing the same ledger twice differed:\n first=%+v\nsecond=%+v", d1, d2)
	}

	// Also compare JSON serializations to catch any ordering nondeterminism.
	j1, _ := json.Marshal(d1)
	j2, _ := json.Marshal(d2)
	if string(j1) != string(j2) {
		t.Fatalf("JSON differed between runs:\n %s\n %s", j1, j2)
	}
}

func TestDebriefEmptyNightStillHasBothTeams(t *testing.T) {
	s, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer s.Close()

	// A night that started and ended with no moves and no winner.
	mustAppend(t, s, ledger.Event{Night: 2, Turn: 0, Actor: "gm", Kind: ledger.KindNightStarted, Evidence: ledger.EvidenceMeasured, Body: json.RawMessage(`{"seed":7}`)})
	mustAppend(t, s, ledger.Event{Night: 2, Turn: 1, Actor: "gm", Kind: ledger.KindNightEnded, Evidence: ledger.EvidenceMeasured, Body: json.RawMessage(`{"state_hash":"abc"}`)})

	resolver := teamOfRoster(map[arena.AgentID]arena.Team{})

	d, err := Debrief(s, 2, resolver)
	if err != nil {
		t.Fatalf("Debrief: %v", err)
	}
	if d.HadWinner {
		t.Errorf("HadWinner = true, want false for a night with no recorded winner")
	}
	for _, team := range []arena.Team{arena.TeamRed, arena.TeamBlue} {
		sum := d.For(team)
		if sum.Team != team {
			t.Errorf("summary for %s has Team=%q", team, sum.Team)
		}
		if sum.MovesApplied != 0 || sum.MovesRejected != 0 || sum.NovelMoves != 0 {
			t.Errorf("%s summary not empty: %+v", team, sum)
		}
		if sum.Wins != 0 || sum.Losses != 0 {
			t.Errorf("%s win/loss = %d/%d, want 0/0", team, sum.Wins, sum.Losses)
		}
	}
}

func TestDebriefNilResolver(t *testing.T) {
	s, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer s.Close()

	if _, err := Debrief(s, 1, nil); err == nil {
		t.Fatalf("Debrief with nil resolver: want error, got nil")
	}
}

func TestDebriefIgnoresOtherNights(t *testing.T) {
	s, teamOf := buildNight(t)

	// Night 1 exists with content; night 99 has nothing.
	d, err := Debrief(s, 99, teamOf)
	if err != nil {
		t.Fatalf("Debrief: %v", err)
	}
	if d.HadWinner {
		t.Errorf("HadWinner = true for empty night 99")
	}
	if got := d.For(arena.TeamRed).MovesApplied; got != 0 {
		t.Errorf("red MovesApplied for night 99 = %d, want 0", got)
	}
}
