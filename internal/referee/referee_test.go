package referee

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
)

// compile-time assertion: a *Referee satisfies the gm.Referee seam so it can be
// wired into gm.Config.Referee.
var _ gm.Referee = (*Referee)(nil)

// newRef builds a referee over a fresh in-memory ledger for a test.
func newRef(t *testing.T) (*Referee, *ledger.Store) {
	t.Helper()
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r, err := New(store)
	if err != nil {
		t.Fatalf("new referee: %v", err)
	}
	return r, store
}

// refereeEvents returns every KindRefereeAct event in the ledger, in Seq order.
func refereeEvents(t *testing.T, store *ledger.Store) []ledger.Event {
	t.Helper()
	all, err := store.All()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	var out []ledger.Event
	for _, e := range all {
		if e.Kind == ledger.KindRefereeAct {
			out = append(out, e)
		}
	}
	return out
}

// bodyAction decodes the "action" field from a referee event body.
func bodyAction(t *testing.T, e ledger.Event) Action {
	t.Helper()
	var b struct {
		Action Action `json:"action"`
	}
	if err := json.Unmarshal(e.Body, &b); err != nil {
		t.Fatalf("decode action from body %s: %v", e.Body, err)
	}
	return b.Action
}

func TestNewRejectsNilStore(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected error for nil store")
	}
}

// TestPauseResumeRecordsAndTogglesState covers Req 7.1 and 7.7: pause then
// resume each append a human-actor referee event with the right action, and
// IsPaused reflects the live state.
func TestPauseResumeRecordsAndTogglesState(t *testing.T) {
	r, store := newRef(t)

	if r.IsPaused() {
		t.Fatal("new referee should not be paused")
	}
	if err := r.Pause(); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if !r.IsPaused() {
		t.Fatal("expected paused after Pause")
	}
	if err := r.Resume(); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if r.IsPaused() {
		t.Fatal("expected not paused after Resume")
	}

	evs := refereeEvents(t, store)
	if len(evs) != 2 {
		t.Fatalf("expected 2 referee events, got %d", len(evs))
	}
	if got := bodyAction(t, evs[0]); got != ActionPause {
		t.Fatalf("event 0 action = %q, want pause", got)
	}
	if got := bodyAction(t, evs[1]); got != ActionResume {
		t.Fatalf("event 1 action = %q, want resume", got)
	}
	for _, e := range evs {
		if e.Actor != ActorHuman {
			t.Fatalf("referee event actor = %q, want %q (Req 7.7)", e.Actor, ActorHuman)
		}
	}
}

// TestGateBlocksWhilePausedUnblocksOnResume proves the pause mechanism the GM
// loop relies on (Req 8.4): a goroutine in Gate blocks while paused and wakes on
// Resume. No real sleeps gate correctness — we synchronize on channels.
func TestGateBlocksWhilePausedUnblocksOnResume(t *testing.T) {
	r, _ := newRef(t)

	if err := r.Pause(); err != nil {
		t.Fatalf("pause: %v", err)
	}

	gated := make(chan struct{})
	go func() {
		r.Gate() // blocks until Resume.
		close(gated)
	}()

	// The gated goroutine must still be blocked: Gate must not return while
	// paused. Give it a brief window to (incorrectly) return.
	select {
	case <-gated:
		t.Fatal("Gate returned while paused; it must block")
	case <-time.After(50 * time.Millisecond):
	}

	if err := r.Resume(); err != nil {
		t.Fatalf("resume: %v", err)
	}

	select {
	case <-gated:
		// Good: Resume unblocked the waiter.
	case <-time.After(2 * time.Second):
		t.Fatal("Gate did not return after Resume")
	}
}

// TestWaitIfPausedRespectsContext proves the cancellable wait returns ctx.Err()
// when cancelled while paused, so a server shutdown can unblock the GM loop.
func TestWaitIfPausedRespectsContext(t *testing.T) {
	r, _ := newRef(t)
	if err := r.Pause(); err != nil {
		t.Fatalf("pause: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.WaitIfPaused(ctx) }()

	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected ctx error from WaitIfPaused after cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitIfPaused did not return after context cancel")
	}
}

// TestWaitIfPausedReturnsImmediatelyWhenRunning confirms the fast path: an
// un-paused referee does not block the GM loop.
func TestWaitIfPausedReturnsImmediatelyWhenRunning(t *testing.T) {
	r, _ := newRef(t)
	if err := r.WaitIfPaused(context.Background()); err != nil {
		t.Fatalf("WaitIfPaused while running: %v", err)
	}
}

// TestVetoRecordsAndIsObservable covers Req 7.2 and 7.7: a veto records a human
// referee event and the caller can observe that the promotion was vetoed, so
// the morning loop honors the override.
func TestVetoRecordsAndIsObservable(t *testing.T) {
	r, store := newRef(t)

	p := Promotion{Team: arena.TeamBlue, FromVersion: 2, ToVersion: 3, PromotionSeq: 42}

	vetoed, err := r.Vetoed(p)
	if err != nil {
		t.Fatalf("vetoed (before): %v", err)
	}
	if vetoed {
		t.Fatal("promotion should not be vetoed before Veto")
	}

	if err := r.Veto(p); err != nil {
		t.Fatalf("veto: %v", err)
	}

	vetoed, err = r.Vetoed(p)
	if err != nil {
		t.Fatalf("vetoed (after): %v", err)
	}
	if !vetoed {
		t.Fatal("promotion should be observable as vetoed after Veto (Req 7.2)")
	}

	// A different promotion is not affected by this veto.
	other := Promotion{Team: arena.TeamRed, FromVersion: 1, ToVersion: 2}
	vetoed, err = r.Vetoed(other)
	if err != nil {
		t.Fatalf("vetoed (other): %v", err)
	}
	if vetoed {
		t.Fatal("unrelated promotion should not read as vetoed")
	}

	evs := refereeEvents(t, store)
	if len(evs) != 1 {
		t.Fatalf("expected 1 referee event, got %d", len(evs))
	}
	if got := bodyAction(t, evs[0]); got != ActionVeto {
		t.Fatalf("action = %q, want veto", got)
	}
	if evs[0].Actor != ActorHuman {
		t.Fatalf("veto actor = %q, want %q (Req 7.7)", evs[0].Actor, ActorHuman)
	}
}

// TestApproveRecords covers the positive counterpart: an approve records a human
// referee event with action "approve" and the approved subject.
func TestApproveRecords(t *testing.T) {
	r, store := newRef(t)

	if err := r.Approve("blue v2->v3"); err != nil {
		t.Fatalf("approve: %v", err)
	}

	evs := refereeEvents(t, store)
	if len(evs) != 1 {
		t.Fatalf("expected 1 referee event, got %d", len(evs))
	}
	if got := bodyAction(t, evs[0]); got != ActionApprove {
		t.Fatalf("action = %q, want approve", got)
	}
	if evs[0].Actor != ActorHuman {
		t.Fatalf("approve actor = %q, want %q (Req 7.7)", evs[0].Actor, ActorHuman)
	}
	var ab approveBody
	if err := json.Unmarshal(evs[0].Body, &ab); err != nil {
		t.Fatalf("decode approve body: %v", err)
	}
	if ab.Subject != "blue v2->v3" {
		t.Fatalf("approve subject = %q, want %q", ab.Subject, "blue v2->v3")
	}
}

// novelMove is a stand-in for a novel Red act the GM escalates to the referee.
func novelMove() gm.Move {
	return gm.Move{Actor: "red-sneak", Type: arena.MoveAct, Target: "vault", Kind: arena.ActBreach}
}

// TestRuleIllegalRejectsAndRecords covers the whistle path: setting the ruling
// to illegal makes Rule return RuleReject and records a "ruling" event with
// legal=false and actor "human" (Req 7.7). It also proves the whistle holds the
// pause until the ruling is issued (Req 8.4).
func TestRuleIllegalRejectsAndRecords(t *testing.T) {
	r, store := newRef(t)

	ruled := make(chan gm.Ruling, 1)
	go func() {
		ruled <- r.Rule(arena.View{}, novelMove(), 1, 5)
	}()

	// The whistle must freeze the night while the GM blocks in Rule.
	waitFor(t, func() bool { return r.WhistlePending() && r.IsPaused() },
		"whistle to be pending and night paused")

	// Rule must still be blocked until a ruling is issued.
	select {
	case <-ruled:
		t.Fatal("Rule returned before a ruling was issued")
	case <-time.After(50 * time.Millisecond):
	}

	if err := r.Ruling(false); err != nil {
		t.Fatalf("ruling: %v", err)
	}

	select {
	case got := <-ruled:
		if got != gm.RuleReject {
			t.Fatalf("Rule = %v, want RuleReject for illegal ruling", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Rule did not return after Ruling(false)")
	}

	// The whistle pause must have lifted once ruled.
	waitFor(t, func() bool { return !r.WhistlePending() && !r.IsPaused() },
		"night to resume after ruling")

	evs := refereeEvents(t, store)
	if len(evs) != 1 {
		t.Fatalf("expected 1 referee event, got %d", len(evs))
	}
	assertRuling(t, evs[0], false)
}

// TestRuleLegalAllowsAndRecords is the positive ruling: legal makes Rule return
// RuleAllow and records a "ruling" event with legal=true, actor "human".
func TestRuleLegalAllowsAndRecords(t *testing.T) {
	r, store := newRef(t)

	ruled := make(chan gm.Ruling, 1)
	go func() {
		ruled <- r.Rule(arena.View{}, novelMove(), 2, 3)
	}()

	waitFor(t, func() bool { return r.WhistlePending() }, "whistle pending")

	if err := r.Ruling(true); err != nil {
		t.Fatalf("ruling: %v", err)
	}

	select {
	case got := <-ruled:
		if got != gm.RuleAllow {
			t.Fatalf("Rule = %v, want RuleAllow for legal ruling", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Rule did not return after Ruling(true)")
	}

	evs := refereeEvents(t, store)
	if len(evs) != 1 {
		t.Fatalf("expected 1 referee event, got %d", len(evs))
	}
	assertRuling(t, evs[0], true)
}

// TestRulingWithoutWhistleErrors: ruling with no pending whistle is an error.
func TestRulingWithoutWhistleErrors(t *testing.T) {
	r, _ := newRef(t)
	if err := r.Ruling(true); err == nil {
		t.Fatal("expected error ruling with no whistle pending")
	}
}

// TestResumeDoesNotClearPendingWhistle: a whistle holds its own pause; an
// explicit Resume must not resume the night past an un-ruled novel move.
func TestResumeDoesNotClearPendingWhistle(t *testing.T) {
	r, _ := newRef(t)

	ruled := make(chan gm.Ruling, 1)
	go func() { ruled <- r.Rule(arena.View{}, novelMove(), 1, 1) }()

	waitFor(t, func() bool { return r.WhistlePending() && r.IsPaused() }, "whistle pending")

	// Resume while a whistle is pending must leave the night paused.
	if err := r.Resume(); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if !r.IsPaused() {
		t.Fatal("Resume must not clear a pending-whistle pause")
	}

	// Clean up: rule so the Rule goroutine returns.
	if err := r.Ruling(false); err != nil {
		t.Fatalf("ruling: %v", err)
	}
	select {
	case <-ruled:
	case <-time.After(2 * time.Second):
		t.Fatal("Rule did not return after ruling")
	}
}

// TestAllRefereeEventsAreHuman asserts Req 7.7 across every action in one run:
// pause, resume, veto, approve and ruling all carry actor "human".
func TestAllRefereeEventsAreHuman(t *testing.T) {
	r, store := newRef(t)

	if err := r.Pause(); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if err := r.Resume(); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if err := r.Veto(Promotion{Team: arena.TeamRed, FromVersion: 1, ToVersion: 2}); err != nil {
		t.Fatalf("veto: %v", err)
	}
	if err := r.Approve("some-change"); err != nil {
		t.Fatalf("approve: %v", err)
	}

	ruled := make(chan gm.Ruling, 1)
	go func() { ruled <- r.Rule(arena.View{}, novelMove(), 3, 7) }()
	waitFor(t, func() bool { return r.WhistlePending() }, "whistle pending")
	if err := r.Ruling(true); err != nil {
		t.Fatalf("ruling: %v", err)
	}
	<-ruled

	evs := refereeEvents(t, store)
	if len(evs) != 5 {
		t.Fatalf("expected 5 referee events, got %d", len(evs))
	}
	wantActions := []Action{ActionPause, ActionResume, ActionVeto, ActionApprove, ActionRuling}
	for i, e := range evs {
		if e.Actor != ActorHuman {
			t.Fatalf("event %d actor = %q, want %q (Req 7.7)", i, e.Actor, ActorHuman)
		}
		if got := bodyAction(t, e); got != wantActions[i] {
			t.Fatalf("event %d action = %q, want %q", i, got, wantActions[i])
		}
		if !e.Evidence.Valid() {
			t.Fatalf("event %d evidence %q invalid", i, e.Evidence)
		}
	}

	// The whole ledger must still verify (the referee writes legal events).
	if err := store.Verify(); err != nil {
		t.Fatalf("ledger verify after referee actions: %v", err)
	}
}

// TestSetPositionStampsEvents confirms referee events are stamped with the GM's
// last reported position so they sit on the night's timeline.
func TestSetPositionStampsEvents(t *testing.T) {
	r, store := newRef(t)
	r.SetPosition(4, 9)
	if err := r.Pause(); err != nil {
		t.Fatalf("pause: %v", err)
	}
	evs := refereeEvents(t, store)
	if len(evs) != 1 {
		t.Fatalf("expected 1 event, got %d", len(evs))
	}
	if evs[0].Night != 4 || evs[0].Turn != 9 {
		t.Fatalf("event stamped night=%d turn=%d, want 4/9", evs[0].Night, evs[0].Turn)
	}
}

// assertRuling checks a ruling event's action, legality and human actor.
func assertRuling(t *testing.T, e ledger.Event, wantLegal bool) {
	t.Helper()
	if e.Actor != ActorHuman {
		t.Fatalf("ruling actor = %q, want %q (Req 7.7)", e.Actor, ActorHuman)
	}
	var rb rulingBody
	if err := json.Unmarshal(e.Body, &rb); err != nil {
		t.Fatalf("decode ruling body: %v", err)
	}
	if rb.Action != ActionRuling {
		t.Fatalf("action = %q, want ruling", rb.Action)
	}
	if rb.Legal != wantLegal {
		t.Fatalf("ruling legal = %v, want %v", rb.Legal, wantLegal)
	}
}

// waitFor polls cond until it is true or a timeout elapses, failing the test on
// timeout. It is a small spin-wait for a state change produced by another
// goroutine; it avoids fixed sleeps that would be either flaky or slow.
func waitFor(t *testing.T, cond func() bool, what string) {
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

// TestDefaultPendingRecordsSystemNotHuman asserts the absent-human default: a
// pending whistle resolved by DefaultPending makes Rule return RuleReject, lifts
// the pause, and records the resolution with actor "system" (never "human").
func TestDefaultPendingRecordsSystemNotHuman(t *testing.T) {
	r, store := newRef(t)
	if err := r.DefaultPending(); err == nil {
		t.Fatal("DefaultPending with no whistle pending should error")
	}

	ruled := make(chan gm.Ruling, 1)
	go func() { ruled <- r.Rule(arena.View{}, novelMove(), 2, 4) }()
	waitFor(t, r.WhistlePending, "whistle to be pending")

	if err := r.DefaultPending(); err != nil {
		t.Fatalf("DefaultPending: %v", err)
	}
	select {
	case got := <-ruled:
		if got != gm.RuleReject {
			t.Fatalf("Rule = %v, want RuleReject from the default", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Rule did not return after DefaultPending")
	}
	waitFor(t, func() bool { return !r.IsPaused() }, "pause to lift")

	evs := refereeEvents(t, store)
	if len(evs) != 1 || evs[0].Actor != ActorSystem {
		t.Fatalf("want one system-actor event, got %d events (first actor %q)", len(evs), firstActor(evs))
	}
}

func firstActor(evs []ledger.Event) string {
	if len(evs) == 0 {
		return ""
	}
	return evs[0].Actor
}
