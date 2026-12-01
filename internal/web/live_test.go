package web

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/referee"
)

// novelView is a stand-in arena view for a whistle test; the referee's Rule
// ignores the view, so an empty one suffices.
func novelView() arena.View { return arena.View{} }

// novelRuleMove is a stand-in novel Red act the GM would escalate to the
// referee, used to raise a whistle in the ruling test.
func novelRuleMove() gm.Move {
	return gm.Move{Actor: "red-sneak", Type: arena.MoveAct, Target: "vault", Kind: arena.ActBreach}
}

// newLiveServer builds a Server wired with a real referee over a fresh
// in-memory ledger, so the SSE freeze and the referee control routes exercise
// the actual pause mechanism (not a stub). It returns the server, its referee
// and the ledger so a test can assert recorded events.
func newLiveServer(t *testing.T) (*Server, *referee.Referee, *ledger.Store) {
	t.Helper()
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ref, err := referee.New(store)
	if err != nil {
		t.Fatalf("new referee: %v", err)
	}

	s, err := New(WithReferee(ref))
	if err != nil {
		t.Fatalf("New(WithReferee): %v", err)
	}
	return s, ref, store
}

// sseReader connects to an httptest server's /events endpoint and parses SSE
// data frames into sseEnvelopes. A single background goroutine owns the
// underlying bufio.Reader and feeds parsed envelopes onto a channel; callers
// only ever receive from that channel, so there is never more than one reader
// on the stream (which would race under -race). Comment heartbeats are skipped
// by the reader goroutine and never reach the channel.
type sseReader struct {
	frames <-chan sseEnvelope
}

// openSSE connects to srv's /events, starts the single reader goroutine, and
// returns a reader plus a cancel that closes the connection. It fails the test
// if the stream does not open.
func openSSE(t *testing.T, srv *httptest.Server) (*sseReader, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events", nil)
	if err != nil {
		cancel()
		t.Fatalf("new request: %v", err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatalf("connect /events: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		t.Fatalf("/events status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		resp.Body.Close()
		cancel()
		t.Fatalf("/events Content-Type = %q, want text/event-stream", ct)
	}

	frames := make(chan sseEnvelope)
	go func() {
		defer close(frames)
		br := bufio.NewReader(resp.Body)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if !strings.HasPrefix(line, "data:") {
				continue // comment heartbeat or blank separator.
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var env sseEnvelope
			if err := json.Unmarshal([]byte(payload), &env); err != nil {
				return
			}
			select {
			case frames <- env:
			case <-ctx.Done():
				return
			}
		}
	}()

	return &sseReader{frames: frames}, func() {
		cancel()
		resp.Body.Close()
	}
}

// nextEnvelope returns the next parsed SSE data frame, or ok=false if none
// arrives within the window (or the stream ended).
func (r *sseReader) nextEnvelope(t *testing.T, within time.Duration) (sseEnvelope, bool) {
	t.Helper()
	select {
	case env, ok := <-r.frames:
		return env, ok
	case <-time.After(within):
		return sseEnvelope{}, false
	}
}

// expectNoEnvelope asserts no data frame arrives within the window — used to
// prove the whistle freeze withholds state (Req 8.4). Heartbeat comments are
// not data frames, so they do not count.
func (r *sseReader) expectNoEnvelope(t *testing.T, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return
		}
		env, ok := r.nextEnvelope(t, left)
		if !ok {
			return
		}
		// A pause notification (banner flags, no map) is allowed: it is how
		// the client learns the whistle is down. A map frame is not.
		if env.State != nil {
			t.Fatalf("expected no map frame while paused, got envelope paused=%v with state", env.Paused)
		}
		if !env.Paused {
			t.Fatal("got a running notification while the whistle was down")
		}
	}
}

// TestSSEDeliversPublishedState proves a subscribed client receives a published
// RenderState as an SSE data frame (Req 8.2). It connects, drains the initial
// snapshot frame, publishes a distinctive state through the Hub, and asserts the
// client reads it back.
func TestSSEDeliversPublishedState(t *testing.T) {
	s, _, _ := newLiveServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	reader, done := openSSE(t, srv)
	defer done()

	// The handler sends an initial frame on connect; drain it.
	if _, ok := reader.nextEnvelope(t, 2*time.Second); !ok {
		t.Fatal("did not receive initial frame")
	}

	want := RenderState{Night: 3, Turn: 7, Theme: "The Whispering Mirror", Perspective: "neutral"}
	s.Hub().Publish(want)

	env, ok := reader.nextEnvelope(t, 2*time.Second)
	if !ok {
		t.Fatal("did not receive published state frame")
	}
	if env.State == nil {
		t.Fatal("published frame carried no state")
	}
	if env.State.Night != want.Night || env.State.Turn != want.Turn || env.State.Theme != want.Theme {
		t.Fatalf("got state %+v, want night=%d turn=%d theme=%q",
			*env.State, want.Night, want.Turn, want.Theme)
	}
	if env.Paused {
		t.Error("published frame marked paused while running")
	}
}

// TestWhistleFreezeWithholdsThenFlushes proves the refined Req 8.4: with the
// referee paused, publishes are withheld (no data frames reach the client), and
// after Resume the client receives the latest (coalesced) state.
func TestWhistleFreezeWithholdsThenFlushes(t *testing.T) {
	s, ref, _ := newLiveServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	reader, done := openSSE(t, srv)
	defer done()

	// Drain the initial frame.
	if _, ok := reader.nextEnvelope(t, 2*time.Second); !ok {
		t.Fatal("did not receive initial frame")
	}

	// Pause: the whistle is down. The Hub observes the referee's IsPaused.
	if err := ref.Pause(); err != nil {
		t.Fatalf("pause: %v", err)
	}

	// Publish several states while paused. Each is withheld and coalesced to
	// the latest; none should reach the client.
	s.Hub().Publish(RenderState{Night: 1, Turn: 1})
	s.Hub().Publish(RenderState{Night: 1, Turn: 2})
	latest := RenderState{Night: 1, Turn: 3, Theme: "held"}
	s.Hub().Publish(latest)

	reader.expectNoEnvelope(t, 300*time.Millisecond)

	// Resume the referee, then flush the Hub (this is what the control route
	// does on resume). The client must now receive exactly the latest state.
	if err := ref.Resume(); err != nil {
		t.Fatalf("resume: %v", err)
	}
	s.Hub().Resume()

	env, ok := reader.nextEnvelope(t, 2*time.Second)
	for ok && env.State == nil {
		// Skip a pause-state notification; the flushed map frame follows.
		env, ok = reader.nextEnvelope(t, 2*time.Second)
	}
	if !ok {
		t.Fatal("did not receive flushed state after resume")
	}
	if env.State.Turn != latest.Turn || env.State.Theme != latest.Theme {
		t.Fatalf("flushed state = %+v, want the latest held state turn=%d theme=%q (coalesced)",
			*env.State, latest.Turn, latest.Theme)
	}
}

// TestRefereePauseResumeReachableWhilePaused proves the control routes drive the
// referee and stay reachable while paused (Req 8.4): POST /referee/pause pauses
// (2xx), and POST /referee/resume resumes (2xx) even though the stream is paused
// at that moment.
func TestRefereePauseResumeReachableWhilePaused(t *testing.T) {
	s, ref, _ := newLiveServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	if code := postRef(t, srv, "pause"); code != http.StatusNoContent {
		t.Fatalf("POST /referee/pause status = %d, want 204", code)
	}
	if !ref.IsPaused() {
		t.Fatal("referee not paused after POST /referee/pause")
	}

	// Still reachable while paused — this is the endpoint that lifts the pause.
	if code := postRef(t, srv, "resume"); code != http.StatusNoContent {
		t.Fatalf("POST /referee/resume status = %d, want 204", code)
	}
	if ref.IsPaused() {
		t.Fatal("referee still paused after POST /referee/resume")
	}
}

// TestRefereeRulingResolvesWhistle drives a pending whistle via referee.Rule in
// a goroutine, POSTs /referee/ruling/legal, and asserts Rule returns RuleAllow
// (the ruling reached the controller through the HTTP route).
func TestRefereeRulingResolvesWhistle(t *testing.T) {
	s, ref, _ := newLiveServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	ruled := make(chan gm.Ruling, 1)
	go func() {
		ruled <- ref.Rule(novelView(), novelRuleMove(), 1, 5)
	}()

	// Wait for the whistle to be pending (the Rule goroutine raised it).
	waitUntil(t, func() bool { return ref.WhistlePending() }, "whistle pending")

	if code := postRef(t, srv, "ruling/legal"); code != http.StatusNoContent {
		t.Fatalf("POST /referee/ruling/legal status = %d, want 204", code)
	}

	select {
	case got := <-ruled:
		if got != gm.RuleAllow {
			t.Fatalf("Rule = %v, want RuleAllow after legal ruling", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Rule did not return after ruling POST")
	}
}

// TestRefereeUnknownActionIs404 asserts an unknown action is rejected with 404.
func TestRefereeUnknownActionIs404(t *testing.T) {
	s, _, _ := newLiveServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	if code := postRef(t, srv, "explode"); code != http.StatusNotFound {
		t.Fatalf("POST /referee/explode status = %d, want 404", code)
	}
}

// TestRefereeGetIs405 asserts the control routes require POST.
func TestRefereeGetIs405(t *testing.T) {
	s, _, _ := newLiveServer(t)
	rec := get(t, s, "/referee/pause")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /referee/pause status = %d, want 405", rec.Code)
	}
}

// TestRefereeEndpointsRecordHumanActor proves every control action records a
// ledger event with actor "human" (Req 7.7): pause, resume, approve and veto
// each land as a KindRefereeAct with the human actor.
func TestRefereeEndpointsRecordHumanActor(t *testing.T) {
	s, _, store := newLiveServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	for _, action := range []string{"pause", "resume", "approve", "veto"} {
		if code := postRef(t, srv, action); code != http.StatusNoContent {
			t.Fatalf("POST /referee/%s status = %d, want 204", action, code)
		}
	}

	all, err := store.All()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	var human int
	for _, e := range all {
		if e.Kind == ledger.KindRefereeAct {
			if e.Actor != referee.ActorHuman {
				t.Fatalf("referee event actor = %q, want %q (Req 7.7)", e.Actor, referee.ActorHuman)
			}
			human++
		}
	}
	if human != 4 {
		t.Fatalf("recorded %d human referee events, want 4", human)
	}
}

// TestRefereeControlsUnavailableWithoutReferee proves a server with no referee
// wired answers the control routes with 503 rather than panicking.
func TestRefereeControlsUnavailableWithoutReferee(t *testing.T) {
	s := newTestServer(t) // default: no referee.
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	if code := postRef(t, srv, "pause"); code != http.StatusServiceUnavailable {
		t.Fatalf("POST /referee/pause without referee = %d, want 503", code)
	}
}

// postRef POSTs to /referee/{action} on the httptest server and returns the
// status code.
func postRef(t *testing.T, srv *httptest.Server, action string) int {
	t.Helper()
	resp, err := srv.Client().Post(srv.URL+"/referee/"+action, "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatalf("POST /referee/%s: %v", action, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// waitUntil polls cond until true or a timeout, failing on timeout. Used to
// synchronize with a goroutine that mutates referee state.
func waitUntil(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
