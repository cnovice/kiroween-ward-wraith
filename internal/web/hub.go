package web

// hub.go — the live-state fan-out for the SSE stream (task 13.2).
//
// # What the Hub is
//
// A Hub is the seam between whatever drives a night forward (the GM/night driver
// wired by task 15's serve command) and the connected browsers watching over
// Server-Sent Events. The driver calls Publish with the latest RenderState as
// the world advances; every subscribed SSE client receives it on its own
// buffered channel and writes it out as an SSE data frame. The Hub owns no
// engine state — it is a pure in-memory broadcast of the render projection, so
// it belongs in the web layer and never leaks back into the engine packages.
//
// # The whistle freeze (refined Requirement 8.4)
//
// When the referee's whistle is down (an explicit Pause, or a pending whistle
// awaiting a ruling) the live stream must emit NO new state and the rendered
// view must freeze until the referee rules. The Hub implements that at the
// publish boundary so the rule is enforced in one place for every client:
//
//   - The Hub holds an optional pauseFunc (set from the referee's IsPaused).
//   - On Publish, if pauseFunc reports paused, the Hub does NOT fan the state
//     out. Instead it COALESCES: it stores the state as the single "held" latest
//     value, overwriting any previously held one. Events are therefore withheld
//     server-side, not discarded — but only the most recent world state is kept,
//     because that is the state the view must show the instant the night
//     resumes (intermediate frames the audience never saw while frozen carry no
//     value, and coalescing bounds memory to one RenderState no matter how long
//     the pause lasts).
//   - When the night resumes, the driver (or the SSE handler, on the next tick)
//     calls Resume on the Hub, which flushes the single held state to every
//     subscriber exactly as a normal Publish would, then clears the held slot.
//
// This gives the exact behaviour the task requires: while paused, subscribers
// receive nothing (the view freezes because no new frames arrive); after resume
// they receive the latest world state (catch-up), coalesced to one frame.
//
// # Concurrency
//
// Publish, Resume, Subscribe and Unsubscribe run across goroutines (the night
// driver on one, HTTP SSE handlers on others). All shared state is guarded by a
// single mutex. Per-subscriber delivery uses a buffered channel; if a slow
// client's buffer is full the Hub coalesces on that client too — it replaces the
// client's pending frame with the newest one rather than blocking the publisher
// or dropping the stream — so one stalled browser can never wedge the broadcast.
// The map of subscribers is only ever ranged over to deliver the SAME state to
// every client, so its iteration order never affects output (this is the web
// layer, not the deterministic engine, but the property holds anyway).

import (
	"sync"
)

// hubChanBuffer is the per-subscriber channel depth. A depth of one is enough:
// the delivery path coalesces to the latest frame when the buffer is full, so a
// subscriber always receives the most recent state and the publisher never
// blocks. Keeping it small bounds memory per client to a single RenderState.
const hubChanBuffer = 1

// Hub fans RenderState updates out to connected SSE clients and enforces the
// whistle freeze (Req 8.4). The zero value is not usable; build one with
// NewHub. A Hub is safe for concurrent use.
type Hub struct {
	mu sync.Mutex
	// subs is the set of live subscriber channels. Keyed by a per-subscription
	// pointer so Unsubscribe is O(1) and never confuses two subscribers that
	// happen to hold equal state.
	subs map[*subscriber]struct{}

	// pauseFunc reports whether the whistle is currently down. It is the
	// referee's IsPaused (or any predicate the driver supplies). When nil the
	// Hub treats the night as never paused, so a Hub with no referee wired still
	// streams normally.
	pauseFunc func() bool

	// held is the single coalesced RenderState withheld while paused, and
	// heldSet records whether there is one to flush on Resume. Only the most
	// recent state is kept (see the package note on coalescing).
	held    RenderState
	heldSet bool
}

// subscriber is one SSE client's delivery slot: a buffered channel the SSE
// handler reads, plus the coalescing logic lives in the Hub around it.
type subscriber struct {
	ch chan RenderState
}

// NewHub builds an empty Hub with no subscribers and no pause predicate (so it
// streams freely until SetPauseFunc wires one).
func NewHub() *Hub {
	return &Hub{subs: make(map[*subscriber]struct{})}
}

// SetPauseFunc installs the predicate the Hub consults to decide whether the
// whistle is down. The server wires the referee's IsPaused here so Publish holds
// state while the night is paused (Req 8.4). Passing nil clears it (the Hub then
// never considers itself paused). Safe to call at construction before any
// subscribers connect.
func (h *Hub) SetPauseFunc(f func() bool) {
	h.mu.Lock()
	h.pauseFunc = f
	h.mu.Unlock()
}

// Subscribe registers a new SSE client and returns its delivery channel plus an
// unsubscribe func the handler must call (via defer) when the client
// disconnects. The channel is buffered; the Hub coalesces to the latest frame
// when the buffer is full, so a reader that falls behind simply receives the
// newest state on its next read and never blocks the publisher.
func (h *Hub) Subscribe() (<-chan RenderState, func()) {
	sub := &subscriber{ch: make(chan RenderState, hubChanBuffer)}
	h.mu.Lock()
	h.subs[sub] = struct{}{}
	h.mu.Unlock()
	return sub.ch, func() { h.unsubscribe(sub) }
}

// Subscribers reports how many SSE clients are currently connected. The serve
// driver reads it to decide whether a human is watching: while at least one
// viewer is connected, a whistle waits for the human's ruling indefinitely.
func (h *Hub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// unsubscribe removes a subscriber and closes its channel. Closing lets a
// handler blocked on a receive observe the close and exit, though handlers
// normally exit on request-context cancellation first.
func (h *Hub) unsubscribe(sub *subscriber) {
	h.mu.Lock()
	if _, ok := h.subs[sub]; ok {
		delete(h.subs, sub)
		close(sub.ch)
	}
	h.mu.Unlock()
}

// Publish broadcasts a RenderState to every subscriber — unless the whistle is
// down, in which case it coalesces the state into the single held slot to be
// flushed on Resume (Req 8.4). It never blocks: per-subscriber delivery
// coalesces when a client's buffer is full.
func (h *Hub) Publish(state RenderState) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.pausedLocked() {
		// Whistle down: withhold and coalesce to the latest state. Events are
		// held server-side, not discarded; only the most recent is retained.
		h.held = state
		h.heldSet = true
		return
	}
	h.fanOutLocked(state)
}

// Resume flushes any state held during a pause to every subscriber and clears
// the held slot. The driver calls it when the referee resumes the night (or the
// server calls it when it observes the pause lift). If nothing was held — no
// Publish happened while paused — Resume is a no-op. Calling Resume while still
// paused flushes nothing (the pause predicate still reports down), so a premature
// Resume cannot leak a frame; the correct call order is resume-the-referee then
// Hub.Resume.
func (h *Hub) Resume() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.heldSet || h.pausedLocked() {
		return
	}
	state := h.held
	h.heldSet = false
	h.held = RenderState{}
	h.fanOutLocked(state)
}

// pausedLocked reports whether the whistle is down. The caller must hold h.mu.
func (h *Hub) pausedLocked() bool {
	return h.pauseFunc != nil && h.pauseFunc()
}

// fanOutLocked delivers state to every subscriber with per-client coalescing.
// The caller must hold h.mu. For each subscriber it tries a non-blocking send;
// if the buffer is full it drains the stale pending frame and retries, so the
// subscriber always ends up holding the newest state and the publisher never
// blocks on a slow reader. Every subscriber receives the identical state, so the
// map range order is irrelevant to what any client observes.
func (h *Hub) fanOutLocked(state RenderState) {
	for sub := range h.subs {
		deliver(sub.ch, state)
	}
}

// deliver pushes state onto ch without blocking, coalescing to the latest frame
// if ch's buffer is full: it drains the stale pending value and sends the new
// one. The drain+send is best-effort — if a racing reader empties the channel
// between the drain and the send the final send still succeeds; if the reader
// fills it again the subscriber still holds a current-enough frame.
func deliver(ch chan RenderState, state RenderState) {
	select {
	case ch <- state:
		return
	default:
	}
	// Buffer full: drop the stale frame and send the fresh one.
	select {
	case <-ch:
	default:
	}
	select {
	case ch <- state:
	default:
	}
}
