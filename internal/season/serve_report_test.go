package season

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/referee"
	"ward-and-wraith/internal/web"
)

// TestWriteSummaryReadsResult checks WriteSummary renders a readable report from
// a demo Result: it names each night, both teams' Elo, the season tally, the
// whistle and the ledger path. It runs the real demo so the summary reflects
// real results.
func TestWriteSummaryReadsResult(t *testing.T) {
	r, _, _ := newRunner(t)
	res, err := r.Run(Config{Nights: DemoNights, BaseSeed: DefaultBaseSeed, Tuned: true})
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	var b strings.Builder
	if err := WriteSummary(&b, res); err != nil {
		t.Fatalf("write summary: %v", err)
	}
	out := b.String()

	for _, want := range []string{
		"7-night run",
		"Night 1",
		"the vault fell",
		"WHISTLE",
		"Night 7",
		"The Secret Passage", // night 7 theme
		"Final Elo",
		"Season: Red",
		"Ledger: (in-memory)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q\n---\n%s", want, out)
		}
	}
}

// TestServeWiring builds the live server and exercises its handler without
// binding a socket or starting the driver: the manor page, the state JSON, the
// Elo chart JSON and the commentary feed all respond 200, and the referee
// control routes are wired (not 503).
func TestServeWiring(t *testing.T) {
	live, err := Serve()
	if err != nil {
		t.Fatalf("serve setup: %v", err)
	}
	defer func() { _ = live.Close() }()

	srv := httptest.NewServer(live.Handler)
	defer srv.Close()

	for _, path := range []string{"/", "/state", "/elo", "/commentary"} {
		resp, err := srv.Client().Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		code := resp.StatusCode
		_ = resp.Body.Close()
		if code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, code)
		}
	}

	resp, err := srv.Client().Post(srv.URL+"/referee/pause", "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatalf("POST /referee/pause: %v", err)
	}
	code := resp.StatusCode
	_ = resp.Body.Close()
	if code == http.StatusServiceUnavailable {
		t.Errorf("POST /referee/pause = 503, want the referee to be wired")
	}
}

// startLive builds a fast-paced live server, starts its driver and returns it
// with an httptest server and a stop func that cancels the driver and waits
// for it to exit before closing the stores.
func startLive(t *testing.T, opts ServeOptions) (*LiveServer, *httptest.Server, func()) {
	t.Helper()
	live, err := ServeWith(opts)
	if err != nil {
		t.Fatalf("serve setup: %v", err)
	}
	srv := httptest.NewServer(live.Handler)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		live.StartDriver(ctx)
	}()
	return live, srv, func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("live driver did not stop")
		}
		srv.Close()
		_ = live.Close()
	}
}

// pressStart POSTs /demo/start and checks the status code.
func pressStart(t *testing.T, srv *httptest.Server, want int) {
	t.Helper()
	resp, err := srv.Client().Post(srv.URL+"/demo/start", "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatalf("POST /demo/start: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("POST /demo/start = %d, want %d", resp.StatusCode, want)
	}
}

// TestServeIdleUntilStartThenReturnsToIdle: serve shows the opening manor and
// plays nothing until Start Demo; a second press while running is 409 and
// starts no second season; when the season ends the server is idle again, the
// button works again, and the new season starts fresh (Elo chart reset).
func TestServeIdleUntilStartThenReturnsToIdle(t *testing.T) {
	live, srv, stop := startLive(t, ServeOptions{
		FrameInterval: time.Millisecond,
		DawnPause:     time.Millisecond,
		AbsentTimeout: 10 * time.Millisecond, // nobody watching: whistles default
	})
	defer stop()

	frames, unsubscribe := live.Hub().Subscribe()

	// Idle on launch: no frames, not running, opening manor at turn 0.
	select {
	case st := <-frames:
		t.Fatalf("frame published before Start Demo (night %d turn %d)", st.Night, st.Turn)
	case <-time.After(200 * time.Millisecond):
	}
	unsubscribe() // a connected viewer would hold the whistle forever
	if live.DemoRunning() {
		t.Fatal("running before Start Demo")
	}
	if st := live.currentFrame(); st.Night != 1 || st.Turn != 0 {
		t.Fatalf("idle frame = night %d turn %d, want night 1 turn 0", st.Night, st.Turn)
	}

	pressStart(t, srv, http.StatusAccepted)
	pressStart(t, srv, http.StatusConflict)
	if !live.DemoRunning() {
		t.Fatal("not running after Start Demo")
	}

	// Concurrent presses on a running season never start another.
	var wg sync.WaitGroup
	var accepted atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if live.StartDemo() {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 0 {
		t.Fatalf("%d presses started a season while one was running", accepted.Load())
	}

	waitFor(t, 30*time.Second, func() bool { return !live.DemoRunning() }, "the season to end and return to idle")
	if st := live.currentFrame(); st.Night != 1 || st.Turn != 0 {
		t.Fatalf("frame after season = night %d turn %d, want the opening manor", st.Night, st.Turn)
	}
	if n := len(live.standings().Red.Points); n != DemoNights {
		t.Fatalf("finished season chart has %d points, want %d", n, DemoNights)
	}
	// No automatic loop: it stays idle.
	time.Sleep(200 * time.Millisecond)
	if live.DemoRunning() {
		t.Fatal("a new season started without a press")
	}

	// A new press starts a fresh season: chart resets, then grows again.
	pressStart(t, srv, http.StatusAccepted)
	waitFor(t, 30*time.Second, func() bool { return !live.DemoRunning() }, "the second season to end")
	if n := len(live.standings().Red.Points); n != DemoNights {
		t.Fatalf("second season chart has %d points, want %d (fresh, not appended)", n, DemoNights)
	}
	if live.seasons != 2 {
		t.Fatalf("seasons = %d, want 2", live.seasons)
	}
}

func waitFor(t *testing.T, within time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// feedIndex returns the position of the first feed line whose themed text
// contains needle, or -1.
func feedIndex(lines []web.FeedLine, needle string) int {
	for i, l := range lines {
		if strings.Contains(l.Themed, needle) {
			return i
		}
	}
	return -1
}

// TestServedWhistleFreezesHubAndResumesOnRuling drives the served demo live
// with a connected viewer: Red's improvised move raises the whistle, the Hub
// stops delivering frames and the commentary is held; the whistle waits for the
// human (no auto-default while a viewer is connected); POST
// /referee/ruling/illegal resumes play, held commentary arrives in order
// (whistle call, then ruling; P11) and the ruling is recorded as a human act.
func TestServedWhistleFreezesHubAndResumesOnRuling(t *testing.T) {
	live, srv, stop := startLive(t, ServeOptions{
		FrameInterval: time.Millisecond,
		DawnPause:     time.Millisecond,
		AbsentTimeout: 50 * time.Millisecond, // irrelevant while a viewer is connected
	})
	defer stop()
	pressStart(t, srv, http.StatusAccepted)

	// A connected viewer: the Hub has a subscriber, as a browser on /events.
	frames, unsubscribe := live.Hub().Subscribe()
	defer unsubscribe()
	drain := func() {
		for {
			select {
			case <-frames:
			default:
				return
			}
		}
	}

	waitFor(t, 20*time.Second, live.Referee.WhistlePending, "the served demo to raise the whistle")
	if !live.Referee.IsPaused() {
		t.Fatal("whistle pending but the night is not paused")
	}

	// Frozen: no frames reach the viewer, and well past the absent timeout the
	// whistle is still waiting for the human.
	drain()
	select {
	case st := <-frames:
		t.Fatalf("hub delivered a frame (night %d turn %d) while the whistle was down", st.Night, st.Turn)
	case <-time.After(400 * time.Millisecond):
	}
	if !live.Referee.WhistlePending() {
		t.Fatal("whistle was auto-resolved while a viewer was connected")
	}
	if feedIndex(live.Feed().Since(0), "WHISTLE") >= 0 {
		t.Fatal("whistle commentary was delivered during the freeze; it must be held")
	}

	resp, err := srv.Client().Post(srv.URL+"/referee/ruling/illegal", "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatalf("POST ruling: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /referee/ruling/illegal = %d, want 204", resp.StatusCode)
	}

	// Play resumes: the pause lifts and frames flow again.
	waitFor(t, 5*time.Second, func() bool { return !live.Referee.IsPaused() }, "the pause to lift")
	select {
	case <-frames:
	case <-time.After(5 * time.Second):
		t.Fatal("no frame after the ruling; the Hub did not resume")
	}

	// Held commentary was delivered in order: the whistle call, then the ruling.
	lines := live.Feed().Since(0)
	wi, ri := feedIndex(lines, "WHISTLE"), feedIndex(lines, "The referee has ruled")
	if wi < 0 || ri < 0 || wi > ri {
		t.Fatalf("commentary order wrong: whistle at %d, ruling at %d", wi, ri)
	}

	// The ruling is in the ledger as a human act.
	events, err := live.Store().All()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	human := false
	for _, e := range events {
		if e.Kind == ledger.KindRefereeAct && e.Actor == referee.ActorHuman && strings.Contains(string(e.Body), `"ruling"`) {
			human = true
		}
	}
	if !human {
		t.Fatal("no human ruling recorded in the ledger")
	}
}

// TestServedWhistleAbsentDefaultAndEloArc drives the served demo with nobody
// watching: the whistle falls back to the absent-referee default after the
// timeout (recorded as actor "system", never "human"), the season keeps
// playing, and the Elo chart grows night by night to the full Night 1..7 arc.
func TestServedWhistleAbsentDefaultAndEloArc(t *testing.T) {
	live, srv, stop := startLive(t, ServeOptions{
		FrameInterval: time.Millisecond,
		DawnPause:     100 * time.Millisecond,
		AbsentTimeout: 100 * time.Millisecond,
	})
	defer stop()
	pressStart(t, srv, http.StatusAccepted)

	elo := func() web.EloChart {
		resp, err := srv.Client().Get(srv.URL + "/elo")
		if err != nil {
			return web.EloChart{}
		}
		defer resp.Body.Close()
		var c web.EloChart
		_ = json.NewDecoder(resp.Body).Decode(&c)
		return c
	}
	var chart web.EloChart
	waitFor(t, 30*time.Second, func() bool {
		chart = elo()
		return len(chart.Red.Points) == DemoNights
	}, "the Elo chart to cover Nights 1..7")
	if len(chart.Blue.Points) != DemoNights {
		t.Fatalf("blue series has %d points, want %d", len(chart.Blue.Points), DemoNights)
	}
	if chart.Red.Current <= 1200 || chart.Blue.Current <= 1200 {
		t.Errorf("both curves should end above 1200: red=%.0f blue=%.0f", chart.Red.Current, chart.Blue.Current)
	}

	events, err := live.Store().All()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	var system, human int
	for _, e := range events {
		if e.Kind != ledger.KindRefereeAct {
			continue
		}
		switch e.Actor {
		case referee.ActorSystem:
			system++
		case referee.ActorHuman:
			human++
		}
	}
	if system == 0 || human != 0 {
		t.Fatalf("absent default: %d system / %d human referee events, want >0 / 0", system, human)
	}
}
