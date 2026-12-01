package web

import (
	"testing"
	"time"
)

// recv reads one RenderState from ch within the window, failing on timeout.
func recv(t *testing.T, ch <-chan RenderState, within time.Duration) RenderState {
	t.Helper()
	select {
	case st := <-ch:
		return st
	case <-time.After(within):
		t.Fatal("timed out waiting for a hub frame")
		return RenderState{}
	}
}

// expectNothing asserts nothing arrives on ch within the window.
func expectNothing(t *testing.T, ch <-chan RenderState, within time.Duration) {
	t.Helper()
	select {
	case st := <-ch:
		t.Fatalf("expected no frame, got %+v", st)
	case <-time.After(within):
	}
}

// TestHubPublishFansOut proves a subscriber receives a published state when the
// whistle is up (no pause predicate wired).
func TestHubPublishFansOut(t *testing.T) {
	h := NewHub()
	ch, unsub := h.Subscribe()
	defer unsub()

	want := RenderState{Night: 2, Turn: 4}
	h.Publish(want)

	got := recv(t, ch, time.Second)
	if got.Night != want.Night || got.Turn != want.Turn {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// TestHubWithholdsWhilePausedAndCoalesces proves the whistle freeze (Req 8.4):
// while the pause predicate reports true, publishes are withheld and coalesced
// to the latest; Resume then flushes exactly one frame carrying the newest.
func TestHubWithholdsWhilePausedAndCoalesces(t *testing.T) {
	paused := true
	h := NewHub()
	h.SetPauseFunc(func() bool { return paused })

	ch, unsub := h.Subscribe()
	defer unsub()

	h.Publish(RenderState{Night: 1, Turn: 1})
	h.Publish(RenderState{Night: 1, Turn: 2})
	h.Publish(RenderState{Night: 1, Turn: 3})

	// Nothing may be delivered while paused.
	expectNothing(t, ch, 100*time.Millisecond)

	// Lift the pause and flush. Exactly the latest state must arrive.
	paused = false
	h.Resume()

	got := recv(t, ch, time.Second)
	if got.Turn != 3 {
		t.Fatalf("flushed turn = %d, want 3 (latest, coalesced)", got.Turn)
	}

	// No further frames: the held slot was cleared, so a second Resume is a
	// no-op.
	h.Resume()
	expectNothing(t, ch, 100*time.Millisecond)
}

// TestHubResumeWhileStillPausedFlushesNothing proves Resume does not leak a
// held frame if the pause predicate still reports down (guards against a
// premature flush racing a not-yet-resumed referee).
func TestHubResumeWhileStillPausedFlushesNothing(t *testing.T) {
	h := NewHub()
	h.SetPauseFunc(func() bool { return true })

	ch, unsub := h.Subscribe()
	defer unsub()

	h.Publish(RenderState{Night: 1, Turn: 9})
	h.Resume() // still paused: must not flush.

	expectNothing(t, ch, 100*time.Millisecond)
}

// TestHubUnsubscribeStopsDelivery proves an unsubscribed client's channel is
// closed and receives no further frames.
func TestHubUnsubscribeStopsDelivery(t *testing.T) {
	h := NewHub()
	ch, unsub := h.Subscribe()

	unsub()
	// After unsubscribe the channel is closed; a receive returns the zero value
	// with ok=false immediately.
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("expected closed channel after unsubscribe")
		}
	case <-time.After(time.Second):
		t.Fatal("channel not closed after unsubscribe")
	}

	// A publish after unsubscribe must not panic (sending to a removed sub).
	h.Publish(RenderState{Night: 5})
}
