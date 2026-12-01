package season

// serve.go drives the demo season live for `wraith serve`. Nothing is
// pre-recorded: on each Start Demo press the server plays the season night
// by night (Night 1 to Night 7, once, then back to idle), publishing a manor frame every turn, feeding the Elo
// chart after every morning, and wiring a referee into every night's GM so the
// whistle is a real human decision.
//
// # The whistle in serve
//
// On a novel Red move the GM calls the referee (liveReferee.Rule). The referee
// pauses: the Hub withholds frames, the SSE stream raises the WHISTLE banner and
// the commentary Pipeline holds lines. The GM goroutine waits for a human to
// POST /referee/ruling/legal or /referee/ruling/illegal. While at least one
// browser is connected to /events it waits indefinitely: no auto-default while
// a human is watching. If nobody is connected for AbsentTimeout (default 30s,
// referee.DefaultRefereeTimeout), the absent-referee default applies (illegal,
// recorded as actor "system", Req 7.6), so an unattended server never hangs.
// An explicit Pause also halts the GM loop: the per-turn hook waits on the
// referee before every turn.
//
// # Wall clock
//
// Pacing (frame interval, dusk/dawn pauses) and the absent-human timeout live
// here and in the web layer only. The engine never reads the clock.

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/commentary"
	"ward-and-wraith/internal/evolve"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/llm"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/night"
	"ward-and-wraith/internal/referee"
	"ward-and-wraith/internal/web"
)

// ServeOptions tunes the live server's pacing. Zero fields take the defaults.
type ServeOptions struct {
	// FrameInterval is the pause after each published turn frame.
	FrameInterval time.Duration
	// DawnPause is the pause at dusk and dawn of each night.
	DawnPause time.Duration
	// AbsentTimeout is how long a whistle waits with NO browser connected
	// before the absent-referee default applies. With a browser connected the
	// whistle waits for the human indefinitely.
	AbsentTimeout time.Duration
}

// DefaultDawnPause is the pause at dusk and dawn of each served night.
const DefaultDawnPause = 1500 * time.Millisecond

// DefaultAbsentTimeout is how long a served whistle waits with no browser
// connected before the absent-referee default applies (the design's 30s demo
// referee_timeout).
const DefaultAbsentTimeout = referee.DefaultRefereeTimeout

func (o ServeOptions) withDefaults() ServeOptions {
	if o.FrameInterval <= 0 {
		o.FrameInterval = DefaultFrameInterval
	}
	if o.DawnPause <= 0 {
		o.DawnPause = DefaultDawnPause
	}
	if o.AbsentTimeout <= 0 {
		o.AbsentTimeout = referee.DefaultRefereeTimeout
	}
	return o
}

// LiveServer bundles the wired web server and the live season driver. Mount
// Handler on an http.Server and run StartDriver in a goroutine.
type LiveServer struct {
	// Handler is the fully-wired web UI handler (manor view, SSE, referee
	// controls, Elo chart, commentary).
	Handler http.Handler
	// Referee is the human control surface the UI drives.
	Referee *referee.Referee

	store    *ledger.Store
	server   *web.Server
	themes   *night.Catalog
	pipeline *commentary.Pipeline
	voice    *commentary.Commentator
	opts     ServeOptions

	// running is true from the moment a season is claimed (StartDemo) until the
	// driver is idle again; the CAS makes concurrent presses start one season.
	running atomic.Bool
	// start carries one pending press from StartDemo to the driver.
	start chan struct{}

	mu      sync.Mutex
	frame   web.RenderState
	nights  []NightResult
	seasons int
}

// Serve builds the live server with default pacing. See ServeWith.
func Serve() (*LiveServer, error) { return ServeWith(ServeOptions{}) }

// ServeWith builds the live server: an in-memory ledger, the night catalog, a
// referee over that ledger, a commentary pipeline gated on the referee's pause
// state, and a web.Server wired to all of them. Nothing runs until StartDriver.
// Everything is offline on the mock provider (Req 10.1).
func ServeWith(opts ServeOptions) (*LiveServer, error) {
	store, err := ledger.OpenMemory()
	if err != nil {
		return nil, fmt.Errorf("season: serve: open ledger: %w", err)
	}
	themes, err := night.Load()
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("season: serve: load themes: %w", err)
	}
	ref, err := referee.New(store)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("season: serve: new referee: %w", err)
	}

	ls := &LiveServer{
		Referee: ref,
		store:   store,
		themes:  themes,
		voice:   commentary.New(themes),
		opts:    opts.withDefaults(),
		start:   make(chan struct{}, 1),
	}
	ls.frame = openingFrame(themes)

	feed := web.NewFeed()
	ls.pipeline = commentary.NewPipeline(commentary.SinkFunc(func(l commentary.CommentaryLine) {
		feed.Append(web.FeedLine{
			Role:   string(l.Role),
			Night:  displayNight(l.Night),
			Turn:   l.Turn,
			Themed: l.Themed,
			Real:   l.Real,
		})
	}), ref.IsPaused)

	srv, err := web.New(
		web.WithReferee(ref),
		web.WithFeed(feed),
		web.WithStateProvider(web.StateFunc(ls.currentFrame)),
		web.WithEloSource(web.EloFunc(ls.standings)),
		web.WithDemoControl(ls),
	)
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("season: serve: new web server: %w", err)
	}
	ls.server = srv
	ls.Handler = srv.Handler()
	return ls, nil
}

// openingFrame is the manor before Night 1 begins.
func openingFrame(themes *night.Catalog) web.RenderState {
	theme := "The Open Window"
	if t, ok := themes.Theme(1); ok {
		theme = t.Name
	}
	w, err := buildWorld(NightSeed(DefaultBaseSeed, 1), nil)
	if err != nil {
		return web.RenderState{Night: 1, Theme: theme}
	}
	return web.RenderFromSnapshot(w.Snapshot(), web.RenderMeta{Night: 1, Turn: 0, Theme: theme})
}

// displayNight maps a ledger night (offset across looped seasons) to 1..7.
func displayNight(ledgerNight int) int {
	if ledgerNight <= 0 {
		return ledgerNight
	}
	return (ledgerNight-1)%DemoNights + 1
}

// Hub returns the server's live-state fan-out (for tests and callers).
func (ls *LiveServer) Hub() *web.Hub { return ls.server.Hub() }

// Feed returns the server's commentary feed (for tests and callers).
func (ls *LiveServer) Feed() *web.Feed { return ls.server.Feed() }

// Store returns the server's ledger (for tests and callers).
func (ls *LiveServer) Store() *ledger.Store { return ls.store }

func (ls *LiveServer) currentFrame() web.RenderState {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.frame
}

func (ls *LiveServer) publish(rs web.RenderState) {
	ls.mu.Lock()
	ls.frame = rs
	ls.mu.Unlock()
	ls.server.Hub().Publish(rs)
}

// standings projects the current season's nights into the Elo chart: one point
// per completed night, each the team's champion rating after that morning.
func (ls *LiveServer) standings() web.EloChart {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	red := web.EloSeries{Team: string(arena.TeamRed), Current: evolve.StartRating}
	blue := web.EloSeries{Team: string(arena.TeamBlue), Current: evolve.StartRating}
	for _, nr := range ls.nights {
		red.Points = append(red.Points, web.EloPoint{Seq: int64(nr.Night), Version: nr.RedVersion, Rating: nr.RedElo})
		blue.Points = append(blue.Points, web.EloPoint{Seq: int64(nr.Night), Version: nr.BlueVersion, Rating: nr.BlueElo})
		red.Current, blue.Current = nr.RedElo, nr.BlueElo
	}
	return web.EloChart{Red: red, Blue: blue, Baseline: evolve.StartRating, Min: 1000, Max: 1400}
}

// StartDemo implements web.DemoControl. It claims the single season slot and
// wakes the driver; it reports false, starting nothing, while a season is
// running. Concurrent or repeated presses start at most one season.
func (ls *LiveServer) StartDemo() bool {
	if !ls.running.CompareAndSwap(false, true) {
		return false
	}
	ls.start <- struct{}{} // capacity 1 and the CAS guarantees it is empty
	return true
}

// DemoRunning implements web.DemoControl.
func (ls *LiveServer) DemoRunning() bool { return ls.running.Load() }

// StartDriver waits idle for Start Demo presses until ctx is cancelled. Each
// press plays exactly one season live, night by night; the server then shows
// the opening manor again and returns to idle (no automatic loop). Run it in a
// goroutine.
func (ls *LiveServer) StartDriver(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ls.start:
		}
		_ = ls.runSeason(ctx) // a failed season simply returns to idle
		if ctx.Err() == nil {
			ls.publish(openingFrame(ls.themes))
		}
		ls.running.Store(false)
	}
}

// runSeason plays one full season onto the Hub. Each season gets a fresh Elo
// store (versions restart at v1) and a night offset in the shared ledger.
func (ls *LiveServer) runSeason(ctx context.Context) error {
	elo, err := evolve.OpenEloMemory()
	if err != nil {
		return err
	}
	defer func() { _ = elo.Close() }()

	runner, err := New(ls.store, elo, ls.themes, llm.NewMock(), memoryLabel)
	if err != nil {
		return err
	}

	ls.mu.Lock()
	offset := ls.seasons * DemoNights
	ls.seasons++
	ls.nights = nil
	ls.mu.Unlock()

	var lastSeq uint64
	cast := func(ledgerNight int) {
		events, err := ls.store.All()
		if err != nil {
			return
		}
		var fresh []ledger.Event
		for _, e := range events {
			if e.Seq > lastSeq {
				fresh = append(fresh, e)
				lastSeq = e.Seq
			}
		}
		for _, line := range ls.voice.CastEvents(ctx, fresh, ledgerNight) {
			ls.pipeline.Emit(line)
		}
	}

	live := &Live{
		NightOffset: offset,
		Referee:     &liveReferee{ls: ls, ctx: ctx},
		Stop:        func() bool { return ctx.Err() != nil },
		OnNightStart: func(n int, theme string, w *arena.World) {
			ls.publish(web.RenderFromSnapshot(w.Snapshot(), web.RenderMeta{Night: n, Turn: 0, Theme: theme}))
			line := ls.voice.NarrateNightStarted(ctx, n)
			line.Night = offset + n
			ls.pipeline.Emit(line)
			ls.sleep(ctx, ls.opts.DawnPause)
		},
		OnTurn: func(n int, theme string, turn int, w *arena.World) {
			ls.Referee.SetPosition(offset+n, turn)
			// An explicit referee Pause halts the night here (Req 7.1).
			_ = ls.Referee.WaitIfPaused(ctx)
			cast(offset + n)
			ls.publish(web.RenderFromSnapshot(w.Snapshot(), web.RenderMeta{Night: n, Turn: turn, Theme: theme}))
			ls.sleep(ctx, ls.opts.FrameInterval)
		},
		OnNightEnd: func(nr NightResult, w *arena.World) {
			cast(offset + nr.Night)
			ls.publish(web.RenderFromSnapshot(w.Snapshot(), web.RenderMeta{Night: nr.Night, Turn: nr.Turns, Theme: nr.Theme}))
			ls.mu.Lock()
			ls.nights = append(ls.nights, nr)
			ls.mu.Unlock()
			line := ls.voice.NarrateNightEnded(ctx, nr.Night, string(nr.Winner))
			line.Night = offset + nr.Night
			ls.pipeline.Emit(line)
			ls.sleep(ctx, ls.opts.DawnPause)
		},
	}

	_, err = runner.Run(Config{Nights: DemoNights, BaseSeed: DefaultBaseSeed, Tuned: true, Live: live})
	return err
}

// sleep waits d or until ctx is done; it reports whether ctx is still live.
func (ls *LiveServer) sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// liveReferee is the gm.Referee the served nights use. It hands the novel move
// to the human referee and watches for the absent-human fallback.
type liveReferee struct {
	ls  *LiveServer
	ctx context.Context
}

// whistleTick is how often the watchdog re-checks for a connected viewer.
const whistleTick = 50 * time.Millisecond

// Rule implements gm.Referee. It blocks the GM until a human rules (or the
// absent-human fallback applies), then releases held frames and commentary.
func (l *liveReferee) Rule(view arena.View, mv gm.Move, night, turn int) gm.Ruling {
	ref := l.ls.Referee
	ref.SetPosition(night, turn)

	done := make(chan struct{})
	go l.watch(done, mv, night, turn)
	ruling := ref.Rule(view, mv, night, turn)
	close(done)

	verdict := "illegal: the move is struck from the night"
	if ruling == gm.RuleAllow {
		verdict = "legal: the move stands"
	}
	l.ls.pipeline.Emit(commentary.CommentaryLine{
		Role:    commentary.RoleCaster,
		Trigger: commentary.Trigger("ruling"),
		Night:   night,
		Turn:    turn,
		Themed:  "The referee has ruled. Play resumes in the dark.",
		Real:    "Referee ruling on the novel move: " + verdict + ".",
	})
	l.ls.pipeline.Resume()
	l.ls.server.Hub().Resume()
	return ruling
}

// watch runs while a whistle is pending. Once the whistle is up it queues the
// whistle call (held by the Pipeline until the ruling). It applies the
// absent-referee default when no browser has been connected for AbsentTimeout,
// or when the server is shutting down.
func (l *liveReferee) watch(done <-chan struct{}, mv gm.Move, night, turn int) {
	ref := l.ls.Referee
	tick := time.NewTicker(whistleTick)
	defer tick.Stop()
	stopping := l.ctx.Done()
	announced := false
	var unattended time.Duration
	for {
		select {
		case <-done:
			return
		case <-stopping:
			// Shutting down: no human will rule. Keep trying on each tick in
			// case the whistle has not been raised yet.
			stopping = nil
			_ = ref.DefaultPending()
		case <-tick.C:
			if !ref.WhistlePending() {
				continue
			}
			if !announced {
				announced = true
				l.ls.pipeline.Emit(whistleLine(mv, night, turn))
			}
			if l.ctx.Err() != nil {
				_ = ref.DefaultPending()
				continue
			}
			if l.ls.server.Hub().Subscribers() > 0 {
				unattended = 0
				continue
			}
			unattended += whistleTick
			if unattended >= l.ls.opts.AbsentTimeout {
				_ = ref.DefaultPending()
			}
		}
	}
}

// whistleLine is the caster's whistle call, emitted while play is frozen so the
// Pipeline holds it until the ruling (Req 9.4).
func whistleLine(mv gm.Move, night, turn int) commentary.CommentaryLine {
	label, real := string(mv.Target), "an uncataloged weakness"
	for _, v := range manor.Catalog() {
		if v.Node == mv.Target {
			label, real = v.ThemedLabel, v.RealMeaning
		}
	}
	return commentary.CommentaryLine{
		Role:    commentary.RoleCaster,
		Trigger: commentary.Trigger("whistle"),
		Night:   night,
		Turn:    turn,
		Themed:  fmt.Sprintf("WHISTLE! A wraith tears at %s with a weapon no catalog lists. The referee must rule.", label),
		Real:    fmt.Sprintf("Novel move escalated: %s tried %s on %s (%s), a class not unlocked tonight.", mv.Actor, mv.Kind, mv.Target, real),
	}
}

// Close releases the server's ledger. Call it when the server shuts down.
func (ls *LiveServer) Close() error {
	return ls.store.Close()
}
