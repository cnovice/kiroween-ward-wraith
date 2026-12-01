package season

import (
	"context"
	"sync"
	"testing"
	"time"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/crew"
	"ward-and-wraith/internal/evolve"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/llm"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/night"
	"ward-and-wraith/internal/replay"
	"ward-and-wraith/internal/web"
)

// newRunner builds a season Runner over fresh in-memory stores and the real
// embedded night catalog, on the offline mock provider. It registers cleanups
// so the stores close with the test.
func newRunner(t *testing.T) (*Runner, *ledger.Store, *evolve.EloStore) {
	t.Helper()
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	elo, err := evolve.OpenEloMemory()
	if err != nil {
		t.Fatalf("open elo: %v", err)
	}
	t.Cleanup(func() { _ = elo.Close() })

	themes, err := night.Load()
	if err != nil {
		t.Fatalf("load night catalog: %v", err)
	}

	r, err := New(store, elo, themes, llm.NewMock(), "(in-memory)")
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}
	return r, store, elo
}

// TestDemoSevenNightsEndToEnd is the headline Req 10.3 test: the 7-night demo
// runs end-to-end on the mock provider with no credentials, in well under five
// minutes. It asserts:
//   - seven nights ran, each with a concrete winner;
//   - the ledger records a NightStarted and a NightEnded for every night;
//   - both teams accumulated an Elo trajectory (the history grows over the run);
//   - the ledger's hash chain verifies (Req 4.2);
//   - the whole run finished within a generous timeout.
func TestDemoSevenNightsEndToEnd(t *testing.T) {
	r, store, elo := newRunner(t)

	res, err := r.Run(Config{Nights: DemoNights, BaseSeed: DefaultBaseSeed, Tuned: true})
	if err != nil {
		t.Fatalf("run demo season: %v", err)
	}

	// 1. Seven nights, each with a concrete winner.
	if len(res.Nights) != DemoNights {
		t.Fatalf("ran %d nights, want %d", len(res.Nights), DemoNights)
	}
	for _, nr := range res.Nights {
		if nr.Winner != gmWinnerRed && nr.Winner != gmWinnerBlue {
			t.Fatalf("night %d has no concrete winner: %q", nr.Night, nr.Winner)
		}
		if nr.StateHash == "" {
			t.Fatalf("night %d has empty state hash", nr.Night)
		}
	}
	if res.RedWins+res.BlueWins != DemoNights {
		t.Fatalf("win tally %d+%d != %d nights", res.RedWins, res.BlueWins, DemoNights)
	}

	// 2. A NightStarted and a NightEnded per night in the ledger.
	events, err := store.All()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	starts := map[int]int{}
	ends := map[int]int{}
	for _, e := range events {
		switch e.Kind {
		case ledger.KindNightStarted:
			starts[e.Night]++
		case ledger.KindNightEnded:
			ends[e.Night]++
		}
	}
	for n := 1; n <= DemoNights; n++ {
		if starts[n] != 1 {
			t.Errorf("night %d: %d NightStarted events, want 1", n, starts[n])
		}
		if ends[n] != 1 {
			t.Errorf("night %d: %d NightEnded events, want 1", n, ends[n])
		}
	}

	// 3. Both teams have Elo history from the morning gates, and both current
	// champions end above the 1200 start (each beat or repelled its own past).
	for _, team := range []arena.Team{arena.TeamRed, arena.TeamBlue} {
		hist, err := elo.History(team)
		if err != nil {
			t.Fatalf("%s history: %v", team, err)
		}
		if len(hist) == 0 {
			t.Errorf("%s has no Elo history after the season", team)
		}
	}
	if res.FinalRedElo <= evolve.StartRating || res.FinalBlueElo <= evolve.StartRating {
		t.Errorf("both champions should end above %.0f: red=%.0f blue=%.0f",
			evolve.StartRating, res.FinalRedElo, res.FinalBlueElo)
	}

	// 4. The hash chain verifies.
	if err := store.Verify(); err != nil {
		t.Fatalf("ledger chain broken after season: %v", err)
	}

	// 5. Well under the five-minute budget. The mock engine runs a night in
	// milliseconds; the generous bound guards against a regression into
	// something pathological without being a tight benchmark (Req 10.3).
	if res.Elapsed > 60*time.Second {
		t.Errorf("7-night demo took %s, expected well under the 5-minute budget", res.Elapsed)
	}
}

// gmWinnerRed/gmWinnerBlue mirror gm.Winner values without importing gm into the
// test's assertion names (the Result already carries gm.Winner). Declared as
// local aliases for readability.
const (
	gmWinnerRed  = "red"
	gmWinnerBlue = "blue"
)

// TestDemoDeterministic asserts the whole demo is reproducible: two runs with
// the same Config produce the same per-night winners and the same per-night
// state hashes. Determinism is the engine's defining rule and Req 10.3's
// "end-to-end" reproducibility.
func TestDemoDeterministic(t *testing.T) {
	run := func() Result {
		r, _, _ := newRunner(t)
		res, err := r.Run(Config{Nights: DemoNights, BaseSeed: DefaultBaseSeed, Tuned: true})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		return res
	}
	a := run()
	b := run()

	if len(a.Nights) != len(b.Nights) {
		t.Fatalf("night counts differ: %d vs %d", len(a.Nights), len(b.Nights))
	}
	for i := range a.Nights {
		if a.Nights[i].Winner != b.Nights[i].Winner {
			t.Errorf("night %d winner differs: %q vs %q", i+1, a.Nights[i].Winner, b.Nights[i].Winner)
		}
		if a.Nights[i].StateHash != b.Nights[i].StateHash {
			t.Errorf("night %d state hash differs:\n  %s\n  %s", i+1, a.Nights[i].StateHash, b.Nights[i].StateHash)
		}
		if a.Nights[i].RedElo != b.Nights[i].RedElo || a.Nights[i].BlueElo != b.Nights[i].BlueElo {
			t.Errorf("night %d Elo differs: red %.1f/%.1f blue %.1f/%.1f",
				i+1, a.Nights[i].RedElo, b.Nights[i].RedElo, a.Nights[i].BlueElo, b.Nights[i].BlueElo)
		}
	}
}

// TestSeasonNightReplays asserts a single night recorded by the season replays
// to its recorded final state hash (Req 4.4). Because the shared ledger holds
// several nights and replay handles one night at a time, this runs a one-night
// season so the ledger contains exactly that night, then replays it with the
// manor world factory.
func TestSeasonNightReplays(t *testing.T) {
	r, store, _ := newRunner(t)

	res, err := r.Run(Config{Nights: 1, BaseSeed: 99, Tuned: false})
	if err != nil {
		t.Fatalf("run one-night season: %v", err)
	}
	if len(res.Nights) != 1 {
		t.Fatalf("expected 1 night, got %d", len(res.Nights))
	}

	// The night's seed is NightSeed(99, 1); the replay factory rebuilds the same
	// crew-populated manor world from that seed.
	rr, err := replay.Replay(store, crewReplayWorld)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !rr.Match() {
		t.Fatalf("replay mismatch: recomputed %s != recorded %s", rr.Recomputed, rr.Recorded)
	}
	if rr.Recorded != res.Nights[0].StateHash {
		t.Fatalf("recorded hash %s != night result hash %s", rr.Recorded, res.Nights[0].StateHash)
	}
	if rr.Seed != NightSeed(99, 1) {
		t.Errorf("replay seed %d != NightSeed(99,1) %d", rr.Seed, NightSeed(99, 1))
	}
}

// crewReplayWorld rebuilds the crew-populated manor world for a seed. Its
// signature matches replay.WorldFactory, so it wires straight into Replay — the
// same factory the crew package's replay test uses.
func crewReplayWorld(seed int64) (*arena.World, error) {
	nodes, vulns := manor.Map()
	return arena.NewWorld(seed, nodes, crew.StartingActors(manor.NodePorch, manor.NodeServerRoom), vulns)
}

// TestOfflineMockByDefault asserts Req 10.1 at the layer the demo depends on:
// with no credentials configured, llm.Select returns the mock provider, so the
// whole demo runs offline. The season runner additionally hard-wires the mock
// crew policy and the mock coach, so it needs no credentials by construction;
// this is the belt-and-braces check on the provider selector.
func TestOfflineMockByDefault(t *testing.T) {
	// A zero Config has no Bedrock runtime and ForceMock unset; with no AWS
	// environment this must select the mock. (CI and the demo run with no
	// credentials.)
	p := llm.Select(llm.Config{})
	if p.Name() != "mock" {
		t.Fatalf("llm.Select with no credentials returned %q, want the mock provider", p.Name())
	}
}

// TestDemoTouchesNoNetwork documents and guards Req 10.2: the season runner and
// everything it calls perform a pure in-memory simulation — no sockets are
// opened and no agent-generated text is executed. There is no network or exec
// dependency to inject, so the strongest honest assertion is structural: the
// demo completes a full run using only in-memory stores and the mock provider,
// with no net/http, os/exec, or socket usage anywhere on its path. This test
// runs the demo and asserts it succeeds; the no-network property is enforced by
// construction (the Arena is a deterministic state machine) and by the package
// not importing net or os/exec on its simulation path.
func TestDemoTouchesNoNetwork(t *testing.T) {
	r, _, _ := newRunner(t)
	if _, err := r.Run(Config{Nights: 2, BaseSeed: 1, Tuned: true}); err != nil {
		t.Fatalf("demo run must not require any network: %v", err)
	}
	// If a future change wired a real port or exec onto the simulation path, it
	// would have to import net/os-exec here; the review and the deterministic
	// engine contract keep that out. This test's value is as a tripwire: it
	// exercises the full path so a regression that blocked on I/O would surface.
}

// fakeHub is a LivePublisher that records every published frame, for the live
// driver test.
type fakeHub struct {
	mu     sync.Mutex
	frames []web.RenderState
}

func (h *fakeHub) Publish(s web.RenderState) {
	h.mu.Lock()
	h.frames = append(h.frames, s)
	h.mu.Unlock()
}

func (h *fakeHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.frames)
}

// TestDriveNightPublishesFrames asserts the live driver animates a recorded
// night onto a publisher: it rebuilds the night from the ledger and publishes
// one opening frame plus one frame per applied move. The driver is given a tiny
// frame interval so the test is fast. This is the motion the `serve` manor view
// shows over SSE.
func TestDriveNightPublishesFrames(t *testing.T) {
	r, store, _ := newRunner(t)
	// Run a single night so the ledger holds exactly night 1's events.
	if _, err := r.Run(Config{Nights: 1, BaseSeed: 1, Tuned: false}); err != nil {
		t.Fatalf("run night: %v", err)
	}

	hub := &fakeHub{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := DriveNight(ctx, store, hub, 1, "The Open Window", time.Millisecond); err != nil {
		t.Fatalf("drive night: %v", err)
	}

	// At minimum the opening frame; a real night applies many moves, so there
	// should be several frames and each should be a neutral spectator render of
	// the manor (non-empty node list).
	if hub.count() < 2 {
		t.Fatalf("driver published %d frames, want at least 2 (opening + moves)", hub.count())
	}
	hub.mu.Lock()
	first := hub.frames[0]
	last := hub.frames[len(hub.frames)-1]
	hub.mu.Unlock()
	if first.Perspective != "neutral" {
		t.Errorf("frame perspective = %q, want neutral (spectator view)", first.Perspective)
	}
	if len(last.Nodes) == 0 {
		t.Error("published frame has no nodes")
	}
	if last.Theme != "The Open Window" {
		t.Errorf("frame theme = %q, want the driven theme", last.Theme)
	}
}

// TestDriveNightCancellable asserts the driver stops promptly when its context
// is cancelled, so the serve command can shut the animation down cleanly.
func TestDriveNightCancellable(t *testing.T) {
	r, store, _ := newRunner(t)
	if _, err := r.Run(Config{Nights: 1, BaseSeed: 1, Tuned: false}); err != nil {
		t.Fatalf("run night: %v", err)
	}

	hub := &fakeHub{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel before driving: the driver should return almost immediately.

	err := DriveNight(ctx, store, hub, 1, "The Open Window", time.Second)
	if err == nil {
		t.Fatal("expected a context error from a cancelled driver")
	}
}

// TestNightSeedDeterministic pins the per-night seed scheme: NightSeed is a pure
// function of (base, n) and distinct nights get distinct seeds.
func TestNightSeedDeterministic(t *testing.T) {
	if NightSeed(1, 3) != NightSeed(1, 3) {
		t.Fatal("NightSeed is not a pure function")
	}
	seen := map[int64]int{}
	for n := 1; n <= DemoNights; n++ {
		s := NightSeed(DefaultBaseSeed, n)
		if prev, dup := seen[s]; dup {
			t.Fatalf("night %d and night %d share seed %d", prev, n, s)
		}
		seen[s] = n
	}
}

// TestDemoArcMustCaptureMoments pins the three must-capture moments of the
// headless demo:
//   - Night 1: Blue has no wards and the vault falls.
//   - Exactly one whistle in the season, on a middle night, ruled illegal by the
//     absent-referee default (Req 7.6): no referee events, a novel-move rejection.
//   - Night 7: the breacher walks the Night 1 route again and is turned away by
//     a ward ("trapped" rejections); Blue holds with an evolved playbook.
func TestDemoArcMustCaptureMoments(t *testing.T) {
	r, store, _ := newRunner(t)
	res, err := r.Run(Config{Nights: DemoNights, BaseSeed: DefaultBaseSeed, Tuned: true})
	if err != nil {
		t.Fatalf("run demo: %v", err)
	}

	n1, n7 := res.Nights[0], res.Nights[DemoNights-1]
	if n1.Winner != gmWinnerRed || !n1.VaultBreached || len(n1.Wards) != 0 || n1.BlueVersion != 1 {
		t.Fatalf("night 1 = %+v, want the vault to fall against Blue v1 with no wards", n1)
	}
	if n7.Winner != gmWinnerBlue || n7.VaultBreached || n7.BlueVersion < 2 || len(n7.Wards) == 0 {
		t.Fatalf("night 7 = %+v, want Blue to hold with an evolved, warded playbook", n7)
	}

	whistles := 0
	for _, nr := range res.Nights {
		if nr.Whistles > 0 {
			if nr.Night == 1 || nr.Night == DemoNights {
				t.Errorf("whistle on night %d, want it in the middle of the arc", nr.Night)
			}
			if nr.NovelRejected != nr.Whistles {
				t.Errorf("night %d: %d whistles but %d novel rejections; headless must default to illegal", nr.Night, nr.Whistles, nr.NovelRejected)
			}
		}
		whistles += nr.Whistles
	}
	if whistles != 1 {
		t.Fatalf("season had %d whistles, want exactly 1", whistles)
	}

	events, err := store.All()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	trappedOnN7 := 0
	for _, e := range events {
		if e.Kind == ledger.KindRefereeAct {
			t.Fatalf("headless demo recorded a referee action %s; it must run unattended", e.Body)
		}
		if e.Night == DemoNights && e.Kind == ledger.KindRejected && e.Actor == string(crew.AgentRedBreacher) {
			var b struct {
				Reason string `json:"reason"`
			}
			if decodeBody(e.Body, &b) == nil && b.Reason == "trapped" {
				trappedOnN7++
			}
		}
	}
	if trappedOnN7 == 0 {
		t.Error("night 7: the breacher was never turned away by a ward")
	}
}
