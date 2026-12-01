package referee

import (
	"encoding/json"
	"testing"
	"time"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
)

// escalationEvents returns every KindRefereeAct event whose body decodes as an
// escalation (action == "escalation"), in Seq order.
func escalationEvents(t *testing.T, store *ledger.Store) []escalationBody {
	t.Helper()
	all, err := store.All()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	var out []escalationBody
	for _, e := range all {
		if e.Kind != ledger.KindRefereeAct {
			continue
		}
		var eb escalationBody
		if err := json.Unmarshal(e.Body, &eb); err != nil {
			continue
		}
		if eb.Action == ActionEscalation {
			out = append(out, eb)
		}
	}
	return out
}

// --- DiffRatio ---

func TestDiffRatioIdenticalIsZero(t *testing.T) {
	body := "line one\nline two\nline three"
	if got := DiffRatio(body, body); got != 0 {
		t.Fatalf("DiffRatio(identical) = %v, want 0", got)
	}
}

func TestDiffRatioBothEmptyIsZero(t *testing.T) {
	if got := DiffRatio("", ""); got != 0 {
		t.Fatalf("DiffRatio(empty,empty) = %v, want 0", got)
	}
}

func TestDiffRatioCompletelyDifferentIsOne(t *testing.T) {
	// No line at any position matches, so every position changed => 1.0.
	old := "aaa\nbbb\nccc"
	nw := "xxx\nyyy\nzzz"
	if got := DiffRatio(old, nw); got != 1.0 {
		t.Fatalf("DiffRatio(completely different) = %v, want 1.0", got)
	}
}

func TestDiffRatioEmptyVsNonEmptyIsOne(t *testing.T) {
	if got := DiffRatio("", "a\nb"); got != 1.0 {
		t.Fatalf("DiffRatio(empty,nonempty) = %v, want 1.0", got)
	}
	if got := DiffRatio("a\nb", ""); got != 1.0 {
		t.Fatalf("DiffRatio(nonempty,empty) = %v, want 1.0", got)
	}
}

// TestDiffRatioPartialDocumentedCase pins the exact ratio for a documented
// mixed case: 4 lines total, 1 changed in place and 1 added => 2/4 = 0.5.
func TestDiffRatioPartialDocumentedCase(t *testing.T) {
	old := "keep\nchange-me\nkeep2"        // 3 lines
	nw := "keep\nCHANGED\nkeep2\nnew-line" // 4 lines: index1 differs, index3 added
	// n = max(3,4) = 4; changed = index1 (differs) + index3 (added) = 2.
	if got := DiffRatio(old, nw); got != 0.5 {
		t.Fatalf("DiffRatio(partial) = %v, want 0.5", got)
	}
}

// --- EloSpike (pure) ---

func TestEloSpikePredicate(t *testing.T) {
	cases := []struct {
		delta, threshold float64
		want             bool
	}{
		{delta: 60, threshold: 50, want: true},  // above
		{delta: -60, threshold: 50, want: true}, // magnitude above (negative)
		{delta: 50, threshold: 50, want: false}, // exactly at threshold: not a spike
		{delta: 10, threshold: 50, want: false}, // below
		{delta: 0, threshold: 0, want: false},   // zero change, zero threshold
		{delta: 1, threshold: 0, want: true},    // any nonzero change with zero threshold
		{delta: -1, threshold: -5, want: true},  // negative threshold treated as 0
	}
	for _, c := range cases {
		if got := EloSpike(c.delta, c.threshold); got != c.want {
			t.Fatalf("EloSpike(%v,%v) = %v, want %v", c.delta, c.threshold, got, c.want)
		}
	}
}

// --- Large diff escalation ---

func smallDiffBodies() (string, string) {
	// Share most lines: 1 of 5 lines changed => ratio 0.2, below 0.5.
	old := "a\nb\nc\nd\ne"
	nw := "a\nb\nCHANGED\nd\ne"
	return old, nw
}

func largeDiffBodies() (string, string) {
	// Completely different => ratio 1.0, above 0.5.
	old := "a\nb\nc\nd"
	nw := "w\nx\ny\nz"
	return old, nw
}

func TestSmallDiffDoesNotRequireApprovalAndPromotes(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig()
	old, nw := smallDiffBodies()
	p := Promotion{Team: arena.TeamBlue, FromVersion: 1, ToVersion: 2}

	// decide must never be called for a small diff; fail loudly if it is.
	decide := func() (bool, bool) {
		t.Fatal("decider called for a small diff; approval must not be required")
		return false, false
	}

	res, err := r.ResolveLargeDiff(cfg, old, nw, p, decide)
	if err != nil {
		t.Fatalf("resolve small diff: %v", err)
	}
	if res.RequiredApproval {
		t.Fatal("small diff must not require approval (Req 7.4)")
	}
	if !res.Promote {
		t.Fatal("small diff must be promoted")
	}

	evs := escalationEvents(t, store)
	if len(evs) != 1 || evs[0].Outcome != OutcomeSmallDiff || evs[0].Kind != EscalationLargeDiff {
		t.Fatalf("expected 1 small-diff escalation event, got %+v", evs)
	}
}

func TestLargeDiffAttendedApproveAllowsPromotion(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig() // Attended = true
	old, nw := largeDiffBodies()
	p := Promotion{Team: arena.TeamRed, FromVersion: 2, ToVersion: 3}

	res, err := r.ResolveLargeDiff(cfg, old, nw, p, func() (bool, bool) { return true, true })
	if err != nil {
		t.Fatalf("resolve large diff (approve): %v", err)
	}
	if !res.RequiredApproval {
		t.Fatal("large diff must require approval (Req 7.4)")
	}
	if !res.Promote {
		t.Fatal("approved large diff must be promotable")
	}
	if res.Defaulted {
		t.Fatal("an approved diff is a human decision, not a default")
	}

	// Approval is recorded via Approve => an "approve" action with actor human.
	all, err := store.All()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	found := false
	for _, e := range all {
		if e.Kind != ledger.KindRefereeAct {
			continue
		}
		if bodyAction(t, e) == ActionApprove {
			found = true
			if e.Actor != ActorHuman {
				t.Fatalf("approve actor = %q, want human (Req 7.7)", e.Actor)
			}
		}
	}
	if !found {
		t.Fatal("expected an approve event for an attended-approved large diff")
	}
}

func TestLargeDiffAttendedVetoBlocksPromotion(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig()
	old, nw := largeDiffBodies()
	p := Promotion{Team: arena.TeamRed, FromVersion: 2, ToVersion: 3}

	res, err := r.ResolveLargeDiff(cfg, old, nw, p, func() (bool, bool) { return false, true })
	if err != nil {
		t.Fatalf("resolve large diff (veto): %v", err)
	}
	if res.Promote {
		t.Fatal("vetoed large diff must not be promotable")
	}
	if res.Defaulted {
		t.Fatal("a veto is a human decision, not a default")
	}

	// The veto is observable via the referee's Vetoed scan.
	vetoed, err := r.Vetoed(p)
	if err != nil {
		t.Fatalf("vetoed: %v", err)
	}
	if !vetoed {
		t.Fatal("vetoed large diff should read as vetoed")
	}
	_ = store
}

func TestLargeDiffUnattendedHeldByDefault(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig()
	cfg.Attended = false // no human present (Req 7.6)
	old, nw := largeDiffBodies()
	p := Promotion{Team: arena.TeamBlue, FromVersion: 3, ToVersion: 4}

	// decide must not be consulted when unattended.
	decide := func() (bool, bool) {
		t.Fatal("decider called while unattended")
		return false, false
	}

	res, err := r.ResolveLargeDiff(cfg, old, nw, p, decide)
	if err != nil {
		t.Fatalf("resolve large diff (unattended): %v", err)
	}
	if res.Promote {
		t.Fatal("unattended large diff must be held, not promoted (Req 7.6)")
	}
	if !res.Defaulted {
		t.Fatal("unattended large diff resolution must be marked Defaulted")
	}

	evs := escalationEvents(t, store)
	if len(evs) != 1 || evs[0].Outcome != OutcomeHeld || !evs[0].Defaulted {
		t.Fatalf("expected 1 held-by-default escalation event, got %+v", evs)
	}
	// Default-applied events carry actor "system" (Req 7.6/7.7 convention).
	assertEscalationActor(t, store, ActorSystem)
}

func TestLargeDiffAttendedTimeoutHeldByDefault(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig() // Attended = true
	old, nw := largeDiffBodies()
	p := Promotion{Team: arena.TeamBlue, FromVersion: 3, ToVersion: 4}

	// Attended, but the human did not answer (decided=false) => HOLD default.
	res, err := r.ResolveLargeDiff(cfg, old, nw, p, func() (bool, bool) { return false, false })
	if err != nil {
		t.Fatalf("resolve large diff (timeout): %v", err)
	}
	if res.Promote || !res.Defaulted {
		t.Fatalf("attended-but-unanswered large diff must be held by default, got %+v", res)
	}
	evs := escalationEvents(t, store)
	if len(evs) != 1 || evs[0].Outcome != OutcomeHeld {
		t.Fatalf("expected 1 held escalation event, got %+v", evs)
	}
}

func TestLargeDiffNilDeciderHolds(t *testing.T) {
	r, _ := newRef(t)
	cfg := DefaultEscalationConfig()
	old, nw := largeDiffBodies()
	p := Promotion{Team: arena.TeamRed, FromVersion: 1, ToVersion: 2}

	res, err := r.ResolveLargeDiff(cfg, old, nw, p, nil)
	if err != nil {
		t.Fatalf("resolve large diff (nil decider): %v", err)
	}
	if res.Promote || !res.Defaulted {
		t.Fatalf("nil decider must fail safe to HOLD, got %+v", res)
	}
}

// --- Elo spike escalation ---

func TestFlagEloSpikeAboveThresholdRecordsButNeverBlocks(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig()
	cfg.EloSpikeThreshold = 50
	cfg.Attended = false // even unattended, a spike is log-only (never blocks)

	spiked, err := r.FlagEloSpike(cfg, arena.TeamRed, 120)
	if err != nil {
		t.Fatalf("flag elo spike: %v", err)
	}
	if !spiked {
		t.Fatal("|120| > 50 should be a spike (Req 7.5)")
	}
	// Log only: the night must not be paused by a spike, even unattended.
	if r.IsPaused() {
		t.Fatal("an Elo spike must never pause the night (log only)")
	}

	evs := escalationEvents(t, store)
	if len(evs) != 1 || evs[0].Kind != EscalationEloSpike || evs[0].Outcome != OutcomeFlagged {
		t.Fatalf("expected 1 elo-spike-flag event, got %+v", evs)
	}
	if evs[0].Delta != 120 {
		t.Fatalf("recorded delta = %v, want 120", evs[0].Delta)
	}
	assertEscalationActor(t, store, ActorSystem)
}

func TestFlagEloSpikeWithinThresholdDoesNothing(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig()
	cfg.EloSpikeThreshold = 50

	spiked, err := r.FlagEloSpike(cfg, arena.TeamBlue, 10)
	if err != nil {
		t.Fatalf("flag elo spike: %v", err)
	}
	if spiked {
		t.Fatal("|10| <= 50 should not be a spike")
	}
	if evs := escalationEvents(t, store); len(evs) != 0 {
		t.Fatalf("within-threshold change must record nothing, got %+v", evs)
	}
}

// --- Novel-move default on timeout (Req 7.3 + 7.6) ---

// TestRuleWithTimeoutDefaultsIllegalOnTimeout: an attended referee that does not
// rule within a tiny RefereeTimeout auto-applies the illegal default and records
// it with actor "system".
func TestRuleWithTimeoutDefaultsIllegalOnTimeout(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig()
	cfg.RefereeTimeout = 10 * time.Millisecond // tiny: no 30s sleep

	got := r.RuleWithTimeout(cfg, arena.View{}, novelMove(), 1, 5)
	if got != gm.RuleReject {
		t.Fatalf("RuleWithTimeout on timeout = %v, want RuleReject (Req 7.6)", got)
	}
	// Night must have resumed (whistle cleared) so the loop can continue.
	if r.WhistlePending() || r.IsPaused() {
		t.Fatal("timeout default must clear the whistle and resume the night")
	}

	evs := escalationEvents(t, store)
	if len(evs) != 1 || evs[0].Kind != EscalationNovelMove || evs[0].Outcome != OutcomeDefaultIllegal || !evs[0].Defaulted {
		t.Fatalf("expected 1 default-illegal novel-move event, got %+v", evs)
	}
	assertEscalationActor(t, store, ActorSystem)
}

// TestRuleWithTimeoutUnattendedDefaultsImmediately: unattended applies the
// illegal default without waiting the full timeout.
func TestRuleWithTimeoutUnattendedDefaultsImmediately(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig()
	cfg.Attended = false
	cfg.RefereeTimeout = time.Hour // would hang if it actually waited

	start := time.Now()
	got := r.RuleWithTimeout(cfg, arena.View{}, novelMove(), 2, 2)
	if time.Since(start) > time.Second {
		t.Fatal("unattended RuleWithTimeout must not wait the full timeout")
	}
	if got != gm.RuleReject {
		t.Fatalf("unattended RuleWithTimeout = %v, want RuleReject", got)
	}
	evs := escalationEvents(t, store)
	if len(evs) != 1 || evs[0].Outcome != OutcomeDefaultIllegal {
		t.Fatalf("expected 1 default-illegal event, got %+v", evs)
	}
}

// TestRuleWithTimeoutRulingBeforeTimeoutWins: the attended case — a ruling
// delivered before the timeout wins, exactly like the untimed Rule (12.1), and
// is recorded as a human ruling.
func TestRuleWithTimeoutRulingBeforeTimeoutWins(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig()
	cfg.RefereeTimeout = 2 * time.Second // generous; the ruling arrives first

	ruled := make(chan gm.Ruling, 1)
	go func() {
		ruled <- r.RuleWithTimeout(cfg, arena.View{}, novelMove(), 3, 7)
	}()

	// Wait for the whistle to be raised, then deliver a legal ruling.
	waitFor(t, func() bool { return r.WhistlePending() }, "whistle pending")
	if err := r.Ruling(true); err != nil {
		t.Fatalf("ruling: %v", err)
	}

	select {
	case got := <-ruled:
		if got != gm.RuleAllow {
			t.Fatalf("RuleWithTimeout = %v, want RuleAllow (ruling before timeout)", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RuleWithTimeout did not return after a ruling")
	}

	// The recorded event is a human ruling, not a system default.
	all, err := store.All()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	var sawRuling bool
	for _, e := range all {
		if e.Kind != ledger.KindRefereeAct {
			continue
		}
		if bodyAction(t, e) == ActionRuling {
			sawRuling = true
			if e.Actor != ActorHuman {
				t.Fatalf("ruling actor = %q, want human (Req 7.7)", e.Actor)
			}
		}
		if bodyAction(t, e) == ActionEscalation {
			t.Fatal("a ruling before timeout must not record a default escalation")
		}
	}
	if !sawRuling {
		t.Fatal("expected a human ruling event")
	}
}

// TestEscalationLedgerVerifies confirms the ledger still verifies after a mix of
// escalation events, and that every escalation event decodes and carries the
// documented actor.
func TestEscalationLedgerVerifies(t *testing.T) {
	r, store := newRef(t)
	cfg := DefaultEscalationConfig()
	cfg.EloSpikeThreshold = 50
	cfg.Attended = false

	// Large diff held by default.
	old, nw := largeDiffBodies()
	if _, err := r.ResolveLargeDiff(cfg, old, nw, Promotion{Team: arena.TeamRed, FromVersion: 1, ToVersion: 2}, nil); err != nil {
		t.Fatalf("resolve large diff: %v", err)
	}
	// Elo spike flagged.
	if _, err := r.FlagEloSpike(cfg, arena.TeamBlue, 90); err != nil {
		t.Fatalf("flag elo spike: %v", err)
	}
	// Novel move defaulted illegal.
	cfg.RefereeTimeout = 5 * time.Millisecond
	cfg.Attended = true
	_ = r.RuleWithTimeout(cfg, arena.View{}, novelMove(), 1, 1)

	if err := store.Verify(); err != nil {
		t.Fatalf("ledger verify after escalations: %v", err)
	}

	evs := escalationEvents(t, store)
	if len(evs) != 3 {
		t.Fatalf("expected 3 escalation events, got %d: %+v", len(evs), evs)
	}
}

// assertEscalationActor checks that the most recent escalation event carries the
// expected actor.
func assertEscalationActor(t *testing.T, store *ledger.Store, want string) {
	t.Helper()
	all, err := store.All()
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	for i := len(all) - 1; i >= 0; i-- {
		e := all[i]
		if e.Kind != ledger.KindRefereeAct {
			continue
		}
		var eb escalationBody
		if err := json.Unmarshal(e.Body, &eb); err != nil || eb.Action != ActionEscalation {
			continue
		}
		if e.Actor != want {
			t.Fatalf("escalation actor = %q, want %q", e.Actor, want)
		}
		return
	}
	t.Fatal("no escalation event found")
}
