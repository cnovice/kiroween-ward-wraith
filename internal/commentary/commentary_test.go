package commentary

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/llm"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/night"
	"ward-and-wraith/internal/replay"
)

// horrorWords is a small vocabulary we expect at least one of to appear in a
// narrator line, as a light proxy for "horror tone" (Req 9.1). The check is
// intentionally lenient: it asserts the voice is themed, not an exact script.
var horrorWords = []string{
	"wraith", "wraiths", "manor", "dark", "dusk", "dawn", "house", "night",
	"grimoire", "mist", "shadow", "breath",
}

func hasAnyFold(s string, words []string) bool {
	low := strings.ToLower(s)
	for _, w := range words {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

// assertPaired fails if a line is missing either half of its themed/real pair
// (Req 9.3): every produced line must carry a non-empty Themed and Real.
func assertPaired(t *testing.T, line CommentaryLine) {
	t.Helper()
	if strings.TrimSpace(line.Themed) == "" {
		t.Errorf("line %s/%s has empty Themed text", line.Role, line.Trigger)
	}
	if strings.TrimSpace(line.Real) == "" {
		t.Errorf("line %s/%s has empty Real explanation", line.Role, line.Trigger)
	}
}

// TestNarratorNightStartEndHaveHorrorAndReal covers Req 9.1 and Req 9.3: the
// narrator speaks a horror-tone line at night start and night end, each with a
// non-empty real explanation.
func TestNarratorNightStartEndHaveHorrorAndReal(t *testing.T) {
	c := New(nil) // no theme catalog -> exercises the templated fallback narrator
	ctx := context.Background()

	start := c.NarrateNightStarted(ctx, 1)
	if start.Role != RoleNarrator || start.Trigger != TriggerNightStarted {
		t.Fatalf("night-started: got role=%s trigger=%s", start.Role, start.Trigger)
	}
	assertPaired(t, start)
	if !hasAnyFold(start.Themed, horrorWords) {
		t.Errorf("night-started Themed is not in a horror tone: %q", start.Themed)
	}

	for _, winner := range []string{"red", "blue", ""} {
		end := c.NarrateNightEnded(ctx, 2, winner)
		if end.Role != RoleNarrator || end.Trigger != TriggerNightEnded {
			t.Fatalf("night-ended(%q): got role=%s trigger=%s", winner, end.Role, end.Trigger)
		}
		assertPaired(t, end)
		if !hasAnyFold(end.Themed, horrorWords) {
			t.Errorf("night-ended(%q) Themed is not in a horror tone: %q", winner, end.Themed)
		}
	}
}

// TestNarratorUsesThemeTexts verifies that when a night theme catalog is
// present, the dusk line's Themed text is the theme's themed_intro and its Real
// is the theme's real_meaning (Req 9.1, 9.3) — themed and real sourced from the
// structured theme data, not invented.
func TestNarratorUsesThemeTexts(t *testing.T) {
	cat, err := night.Load()
	if err != nil {
		t.Skipf("night catalog unavailable: %v", err)
	}
	c := New(cat)
	theme, ok := cat.Theme(1)
	if !ok {
		t.Fatal("expected at least one night theme")
	}
	start := c.NarrateNightStarted(context.Background(), 1)
	if start.Themed != theme.ThemedIntro {
		t.Errorf("Themed = %q, want themed_intro %q", start.Themed, theme.ThemedIntro)
	}
	if start.Real != theme.RealMeaning {
		t.Errorf("Real = %q, want real_meaning %q", start.Real, theme.RealMeaning)
	}
	assertPaired(t, start)
}

// TestNarratePromotedPaired covers the design's Promoted narrator trigger.
func TestNarratePromotedPaired(t *testing.T) {
	c := New(nil)
	for _, team := range []string{"red", "blue"} {
		line := c.NarratePromoted(context.Background(), 7, team, 3)
		if line.Role != RoleNarrator || line.Trigger != TriggerPromoted {
			t.Fatalf("promoted(%s): role=%s trigger=%s", team, line.Role, line.Trigger)
		}
		assertPaired(t, line)
		if !strings.Contains(line.Real, "version 3") {
			t.Errorf("promoted Real should mention the new version: %q", line.Real)
		}
	}
}

// --- caster tests ---

// outcomeShape mirrors the "outcome" object the GM records in a KindMove body.
type outcomeShape struct {
	Accepted      bool     `json:"accepted"`
	Reason        string   `json:"reason"`
	Changed       []string `json:"changed,omitempty"`
	VaultBreached bool     `json:"vault_breached,omitempty"`
}

// moveBodyShape mirrors internal/gm/record.go's move body: replay's move fields
// at the top level plus the measured outcome under "outcome".
type moveBodyShape struct {
	replay.MoveBody
	Outcome outcomeShape `json:"outcome"`
}

// moveEvent builds a KindMove ledger event carrying the GM's move+outcome body,
// so the caster decodes it as it would a real recorded night.
func moveEvent(nightNo, turn int, actor string, mv arena.Move, changed []string, vault bool) ledger.Event {
	body, err := json.Marshal(moveBodyShape{
		MoveBody: replay.MoveBodyFromMove(mv),
		Outcome:  outcomeShape{Accepted: true, Reason: "ok", Changed: changed, VaultBreached: vault},
	})
	if err != nil {
		panic(err)
	}
	return ledger.Event{Night: nightNo, Turn: turn, Actor: actor, Kind: ledger.KindMove, Body: body}
}

// rejectEvent builds a KindRejected event for an actor.
func rejectEvent(nightNo, turn int, actor string) ledger.Event {
	body, _ := json.Marshal(struct {
		Agent  string `json:"agent"`
		Reason string `json:"reason"`
	}{Agent: actor, Reason: "not-adjacent"})
	return ledger.Event{Night: nightNo, Turn: turn, Actor: actor, Kind: ledger.KindRejected, Body: body}
}

// TestCasterBreachHasRealMeaning covers Req 9.2 and Req 9.3: a breach produces a
// caster line whose Real explanation is the manor catalog's real meaning for the
// breached node.
func TestCasterBreachHasRealMeaning(t *testing.T) {
	c := New(nil)
	// The 2nd-floor window carries the exposed-admin-port vuln.
	ev := moveEvent(1, 4, "red-wraith",
		arena.Move{Actor: "red-wraith", Type: arena.MoveAct, Target: manor.NodeWindow, Kind: arena.ActBreach},
		[]string{"breached"}, false)

	lines := c.CastEvents(context.Background(), []ledger.Event{ev}, 1)
	if len(lines) != 1 {
		t.Fatalf("expected 1 caster line, got %d", len(lines))
	}
	line := lines[0]
	if line.Role != RoleCaster || line.Trigger != TriggerBreach {
		t.Fatalf("got role=%s trigger=%s", line.Role, line.Trigger)
	}
	assertPaired(t, line)
	if !strings.Contains(line.Real, "admin console port") {
		t.Errorf("breach Real should carry the node's real meaning, got %q", line.Real)
	}
}

// TestCasterVaultReached covers the vault-reached caster call (Req 9.2, 9.3).
func TestCasterVaultReached(t *testing.T) {
	c := New(nil)
	ev := moveEvent(3, 9, "red-wraith",
		arena.Move{Actor: "red-wraith", Type: arena.MoveAct, Target: manor.NodeVault, Kind: arena.ActExfiltrate},
		[]string{"exfiltrated"}, true)

	lines := c.CastEvents(context.Background(), []ledger.Event{ev}, 0)
	if len(lines) != 1 {
		t.Fatalf("expected 1 caster line, got %d", len(lines))
	}
	line := lines[0]
	if line.Trigger != TriggerVaultReached {
		t.Fatalf("trigger = %s, want vault_reached", line.Trigger)
	}
	assertPaired(t, line)
	if !strings.Contains(strings.ToLower(line.Real), "exfiltrat") {
		t.Errorf("vault Real should mention exfiltration, got %q", line.Real)
	}
}

// TestCasterTrapSprung covers the trap caster call (Req 9.2, 9.3).
func TestCasterTrapSprung(t *testing.T) {
	c := New(nil)
	ev := moveEvent(1, 2, "blue-hunter",
		arena.Move{Actor: "blue-hunter", Type: arena.MoveAct, Target: manor.NodeServerRoom, Kind: arena.ActTrap},
		[]string{"trapped"}, false)

	lines := c.CastEvents(context.Background(), []ledger.Event{ev}, 0)
	if len(lines) != 1 || lines[0].Trigger != TriggerTrapSprung {
		t.Fatalf("expected one trap_sprung line, got %+v", lines)
	}
	assertPaired(t, lines[0])
}

// TestCasterRejectionStreak covers the rejection-streak caster call (Req 9.2):
// three consecutive rejections by the same agent fire exactly one streak line.
func TestCasterRejectionStreak(t *testing.T) {
	c := New(nil)
	events := []ledger.Event{
		rejectEvent(1, 1, "red-wraith"),
		rejectEvent(1, 2, "red-wraith"),
		rejectEvent(1, 3, "red-wraith"), // third in a row -> fires
		rejectEvent(1, 4, "red-wraith"), // still going, but must not re-fire
	}
	lines := c.CastEvents(context.Background(), events, 1)
	streaks := 0
	for _, l := range lines {
		if l.Trigger == TriggerRejectionStreak {
			streaks++
			assertPaired(t, l)
		}
	}
	if streaks != 1 {
		t.Fatalf("expected exactly 1 rejection-streak line, got %d (lines=%+v)", streaks, lines)
	}

	// A move between rejections breaks the streak so it must not fire.
	mixed := []ledger.Event{
		rejectEvent(1, 1, "red-wraith"),
		rejectEvent(1, 2, "red-wraith"),
		moveEvent(1, 3, "red-wraith", arena.Move{Actor: "red-wraith", Type: arena.MoveLook}, nil, false),
		rejectEvent(1, 4, "red-wraith"),
	}
	for _, l := range c.CastEvents(context.Background(), mixed, 1) {
		if l.Trigger == TriggerRejectionStreak {
			t.Fatalf("streak should have been broken by the move, but a streak line fired")
		}
	}
}

// TestCasterOrdinaryMovesSilent verifies the caster does not speak on ordinary
// moves (a look, a step) — only significant events are called (Req 9.2).
func TestCasterOrdinaryMovesSilent(t *testing.T) {
	c := New(nil)
	events := []ledger.Event{
		moveEvent(1, 1, "red-wraith", arena.Move{Actor: "red-wraith", Type: arena.MoveLook}, nil, false),
		moveEvent(1, 2, "red-wraith", arena.Move{Actor: "red-wraith", Type: arena.MoveMove, Target: manor.NodeLobby}, []string{"moved"}, false),
	}
	if lines := c.CastEvents(context.Background(), events, 1); len(lines) != 0 {
		t.Fatalf("expected no caster lines for ordinary moves, got %+v", lines)
	}
}

// --- determinism ---

// TestTemplatedFallbackDeterministic covers the design's determinism guarantee:
// with no LLM, the same events yield byte-identical lines across runs.
func TestTemplatedFallbackDeterministic(t *testing.T) {
	c := New(nil)
	ctx := context.Background()
	events := []ledger.Event{
		moveEvent(1, 4, "red-wraith", arena.Move{Actor: "red-wraith", Type: arena.MoveAct, Target: manor.NodeWindow, Kind: arena.ActBreach}, []string{"breached"}, false),
		rejectEvent(1, 5, "red-wraith"),
		rejectEvent(1, 6, "red-wraith"),
		rejectEvent(1, 7, "red-wraith"),
		moveEvent(1, 8, "red-wraith", arena.Move{Actor: "red-wraith", Type: arena.MoveAct, Target: manor.NodeVault, Kind: arena.ActExfiltrate}, []string{"exfiltrated"}, true),
	}
	run := func() []CommentaryLine {
		out := []CommentaryLine{c.NarrateNightStarted(ctx, 1)}
		out = append(out, c.CastEvents(ctx, events, 1)...)
		out = append(out, c.NarrateNightEnded(ctx, 1, "red"))
		return out
	}
	a, b := run(), run()
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	if string(ab) != string(bb) {
		t.Fatalf("templated commentary is not deterministic:\n run1=%s\n run2=%s", ab, bb)
	}
}

// TestEnrichmentKeepsRealAccurate verifies that supplying an LLM provider can
// change the Themed voice but never the Real explanation (design): the Real
// field is sourced from structured data, so it must be identical with and
// without the provider, while Themed may differ.
func TestEnrichmentKeepsRealAccurate(t *testing.T) {
	ctx := context.Background()
	plain := New(nil)
	enriched := New(nil, WithProvider(llm.NewMock()))

	ev := moveEvent(1, 4, "red-wraith",
		arena.Move{Actor: "red-wraith", Type: arena.MoveAct, Target: manor.NodeWindow, Kind: arena.ActBreach},
		[]string{"breached"}, false)

	p := plain.CastEvents(ctx, []ledger.Event{ev}, 1)[0]
	e := enriched.CastEvents(ctx, []ledger.Event{ev}, 1)[0]

	if p.Real != e.Real {
		t.Errorf("Real must not change under enrichment:\n plain=%q\n enriched=%q", p.Real, e.Real)
	}
	if strings.TrimSpace(e.Themed) == "" {
		t.Errorf("enriched Themed must be non-empty")
	}
}
