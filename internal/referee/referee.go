// Package referee is the human-in-the-loop control surface for a night: the
// whistle. A single human referee watches a night run and may step in at any
// time to PAUSE and RESUME play, VETO a playbook promotion, APPROVE a change
// that required sign-off, or RULE on a novel move the Game Master escalated.
// Every one of those actions is recorded in the append-only ledger as a
// KindRefereeAct event with actor "human" (Requirement 7.7), so the ledger is a
// complete account of every human intervention.
//
// # What this package owns (task 12.1) and what it does not (12.2)
//
//   - 12.1 (here): the control surface itself — Pause/Resume (Req 7.1),
//     Veto (Req 7.2), Approve, and the Rule path that satisfies gm.Referee,
//     plus the pause/whistle mechanism that freezes the night, and the
//     recording of every action with actor "human" (Req 7.7).
//   - 12.2 (separate): the escalation triggers (novel move, large diff, Elo
//     spike) and the absent-referee defaults (novel → illegal, large diff →
//     hold, Elo spike → log only). This package provides the Rule seam those
//     escalations resolve through; it does not decide when to escalate.
//
// # The pause mechanism and the refined Requirement 8.4
//
// Pause is the heart of the whistle. Refined Req 8.4 requires that when the
// whistle fires the live event stream is suspended entirely and the rendered
// view freezes until the referee issues a ruling. We model that as a single
// authoritative paused state that TWO consumers observe:
//
//  1. the GM turn loop, which calls Gate (or WaitIfPaused) before advancing a
//     turn and blocks while paused, so NO turns advance; and
//  2. the SSE event stream (task 13.2), which observes the same state and, while
//     paused, emits nothing — because the GM is blocked, there are no new events
//     to send, so the view freezes naturally. 13.2 does not need a separate
//     client-side freeze: it withholds events while IsPaused is true and resumes
//     flushing after Resume closes the pause.
//
// A pending whistle ruling is the same mechanism: raiseWhistle pauses the night
// and blocks the GM inside Rule until the human supplies a ruling, at which
// point the whistle pause lifts. So a whistle freezes the stream for exactly the
// same reason an explicit Pause does — no events are produced while the GM waits.
//
// # Determinism
//
// The engine is deterministic: the same seed and the same move list reproduce
// the same state. Referee actions are a human, out-of-band input, not part of
// that determinism — their TIMING is not reproducible and must never feed engine
// randomness. What IS deterministic is that each action is recorded as a ledger
// event; replay treats those recorded KindRefereeAct events as data (an account
// of what the human did), never as a source of engine randomness. A referee's
// ruling that allowed a move shows up in the ledger as the move that followed
// it; replay re-applies the recorded moves, so the human decision is already
// baked into the recorded sequence.
//
// # Concurrency
//
// The server (task 13.2) runs the GM turn loop in one goroutine while referee
// actions arrive from HTTP handlers in another. The Referee is safe for that:
// its state is guarded by a mutex, and the blocking Gate/WaitIfPaused and the
// whistle handshake use channel signalling so a Resume or a ruling delivered
// from the HTTP goroutine unblocks the GM goroutine.
//
// # Dependency rules
//
// referee may import arena, ledger and gm (it implements gm.Referee from the
// outside, which is fine because gm.Referee is an interface gm accepts via
// Config — gm never imports referee, so there is no cycle). It must not import
// web, llm or crew. It reads no wall clock and iterates no map in a way that
// affects output.
package referee

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
)

// ActorHuman is the ledger actor attributed to every referee action (Req 7.7).
// It matches the "human" actor the GM reserves for human-in-the-loop events.
const ActorHuman = "human"

// Action names a referee action as recorded in the ledger body's "action"
// field. The set is closed to the actions task 12.1 implements plus INJECT,
// which is a documented stretch (task 19) not wired here.
type Action string

const (
	// ActionPause suspends the night: the GM loop blocks and the event stream
	// emits nothing (Req 7.1, 8.4).
	ActionPause Action = "pause"
	// ActionResume resumes a paused night, unblocking the GM loop (Req 7.1).
	ActionResume Action = "resume"
	// ActionVeto rejects a playbook promotion even after it passed the gate
	// (Req 7.2).
	ActionVeto Action = "veto"
	// ActionApprove approves a change that required referee sign-off (the
	// positive counterpart to veto; the trigger is task 12.2).
	ActionApprove Action = "approve"
	// ActionRuling records the referee's decision on a novel move raised by a
	// whistle (Req 7.3 path; the escalation itself is task 12.2).
	ActionRuling Action = "ruling"
)

// Promotion identifies a playbook promotion the referee may veto. It is a
// self-contained descriptor so this package need not import evolve (which may
// itself import referee): the morning-loop caller fills it from the
// evolve.GateResult it just produced (team, from/to version, and the ledger Seq
// of the KindPromoted event the gate appended).
type Promotion struct {
	// Team is the side the promoted playbook belongs to.
	Team arena.Team
	// FromVersion is the version being promoted away from.
	FromVersion int
	// ToVersion is the candidate version that passed the gate.
	ToVersion int
	// PromotionSeq is the ledger Seq of the KindPromoted event the gate wrote.
	// Zero when the caller has none to reference; the veto is still recorded.
	PromotionSeq uint64
}

// String renders a promotion as "team vN->vM" for logs and ledger-free messages.
func (p Promotion) String() string {
	return fmt.Sprintf("%s v%d->v%d", p.Team, p.FromVersion, p.ToVersion)
}

// Referee is the human control surface for a running night. Build it with New,
// pass it to gm.Config.Referee so the GM consults it on a novel move, and drive
// its actions (Pause/Resume/Veto/Approve and the whistle ruling) from the UI or
// a test. All methods are safe for concurrent use.
type Referee struct {
	store *ledger.Store

	mu sync.Mutex
	// paused is the authoritative pause state both the GM loop and the event
	// stream observe (Req 8.4). It is true between a Pause and the matching
	// Resume, and also for the duration of a pending whistle ruling.
	paused bool
	// resumed is closed to wake every goroutine blocked in Gate / WaitIfPaused
	// when the night resumes. A fresh channel is installed on each pause so
	// successive pause/resume cycles each get their own signal; it is nil while
	// not paused.
	resumed chan struct{}

	// pendingWhistle holds the in-flight whistle handshake while the GM is
	// blocked in Rule waiting for the human to rule. Nil when no whistle is
	// pending. The GM blocks on its decided channel; a Ruling call delivers the
	// decision and closes it.
	pendingWhistle *whistle

	// night/turn stamp referee events so they sit on the same timeline as the
	// GM's events. The GM loop reports its position via SetPosition; a human
	// action that arrives mid-turn is stamped with the last position seen.
	night int
	turn  int
}

// whistle is the handshake for one pending ruling. The GM goroutine waits on
// decided; the referee (HTTP/test goroutine) sets ruling and closes decided.
type whistle struct {
	mv      gm.Move
	ruling  gm.Ruling
	decided chan struct{}
	once    sync.Once
	// defaulted is true when DefaultPending resolved the whistle (no human
	// ruled). Rule then records a system default, not a human action.
	defaulted bool
}

// New builds a Referee that records to store. store must be non-nil: every
// referee action is a ledger event (Req 7.7), so a referee with nowhere to
// record is a programming error.
func New(store *ledger.Store) (*Referee, error) {
	if store == nil {
		return nil, errors.New("referee: nil ledger store")
	}
	return &Referee{store: store}, nil
}

// SetPosition records the GM's current night/turn so subsequent referee events
// are stamped on the same timeline. The GM loop calls it as it advances; it is
// cheap and safe to call every turn. It never blocks and never records.
func (r *Referee) SetPosition(night, turn int) {
	r.mu.Lock()
	r.night, r.turn = night, turn
	r.mu.Unlock()
}

// IsPaused reports whether the night is currently paused — by an explicit Pause
// that has not been resumed, or by a whistle awaiting a ruling. The SSE stream
// (task 13.2) reads this to decide whether to withhold events: while true it
// emits nothing, so the rendered view freezes (Req 8.4).
func (r *Referee) IsPaused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paused
}

// Pause suspends the night (Req 7.1) and records a KindRefereeAct "pause" event
// with actor "human" (Req 7.7). After Pause returns, IsPaused is true and any
// goroutine that calls Gate/WaitIfPaused blocks until a matching Resume.
//
// Pause is idempotent with respect to state: pausing an already-paused night
// leaves it paused (and still records the action, because the human did take
// it). A whistle-induced pause and an explicit Pause share the same state; an
// explicit Pause during a pending whistle keeps the night paused and is recorded.
func (r *Referee) Pause() error {
	r.mu.Lock()
	if !r.paused {
		r.paused = true
		r.resumed = make(chan struct{})
	}
	r.mu.Unlock()
	return r.record(ActionPause, pauseBody{Action: ActionPause})
}

// Resume lifts an explicit pause (Req 7.1) and records a KindRefereeAct
// "resume" event. It wakes every goroutine blocked in Gate/WaitIfPaused so the
// GM loop continues and the SSE stream (13.2) begins flushing again.
//
// Resume does NOT resolve a pending whistle: a whistle holds its own pause until
// a Ruling is issued, because the night cannot safely continue past a novel move
// until the human has ruled on it. If a whistle is pending, Resume records the
// action but leaves the night paused; the operator must Rule to clear it.
func (r *Referee) Resume() error {
	r.mu.Lock()
	if r.pendingWhistle == nil && r.paused {
		r.clearPauseLocked()
	}
	r.mu.Unlock()
	return r.record(ActionResume, pauseBody{Action: ActionResume})
}

// clearPauseLocked lifts the paused state and wakes any blocked waiters. The
// caller must hold r.mu.
func (r *Referee) clearPauseLocked() {
	r.paused = false
	if r.resumed != nil {
		close(r.resumed)
		r.resumed = nil
	}
}

// Gate blocks the caller while the night is paused and returns as soon as it is
// resumed. The GM turn loop calls Gate once before each turn (or each agent) so
// that no turn advances while the whistle is down. It returns immediately when
// the night is not paused.
//
// Gate is the simple, context-free form used by the engine loop; use
// WaitIfPaused when a cancellable wait is needed (e.g. a server shutting down).
func (r *Referee) Gate() {
	_ = r.WaitIfPaused(context.Background())
}

// WaitIfPaused blocks until the night is resumed or ctx is done. It returns nil
// when the night was not paused or was resumed, and ctx.Err() if ctx is
// cancelled first. It re-checks state after each wake so a whistle that pauses
// again (or a spurious wake) keeps the caller blocked until the night is truly
// running.
func (r *Referee) WaitIfPaused(ctx context.Context) error {
	for {
		r.mu.Lock()
		if !r.paused {
			r.mu.Unlock()
			return nil
		}
		ch := r.resumed
		r.mu.Unlock()

		if ch == nil {
			// Paused with no signal channel installed yet (a transient window
			// between setting paused and installing the channel): honor ctx and
			// loop to re-read state.
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			continue
		}
		select {
		case <-ch:
			// Woken by a Resume (or a whistle clearing); loop to re-check state.
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Veto rejects a playbook promotion even after it passed the gate (Req 7.2) and
// records a KindRefereeAct "veto" event naming the vetoed promotion.
//
// # Contract with the gate (task 11.3)
//
// The gate records a KindPromoted event when a candidate wins its matches; a
// veto is a referee OVERRIDE recorded AFTER that. The ledger keeps both events —
// the promotion that passed the gate and the human veto that reversed it — so
// the audit trail is honest about what happened. The CALLER (the morning loop)
// must honor the veto by NOT finalizing the promotion: it consults Vetoed
// before advancing its current-version pointer. The referee does not reach into
// evolve's state; it records the decision and the caller enforces it. This keeps
// the coupling one-directional (caller -> referee) and avoids an import cycle.
func (r *Referee) Veto(p Promotion) error {
	return r.record(ActionVeto, vetoBody{
		Action:       ActionVeto,
		Team:         p.Team,
		FromVersion:  p.FromVersion,
		ToVersion:    p.ToVersion,
		PromotionSeq: p.PromotionSeq,
	})
}

// Vetoed reports whether a given promotion has been vetoed by scanning the
// ledger for a KindRefereeAct "veto" event matching the promotion's team and
// from/to versions. The morning-loop caller consults this before finalizing a
// promotion (see Veto's contract). It reads the recorded ledger rather than
// holding separate mutable state, so the answer is exactly what the audit trail
// says. The scan walks events in Seq order (ledger.All), so it is deterministic.
func (r *Referee) Vetoed(p Promotion) (bool, error) {
	events, err := r.store.All()
	if err != nil {
		return false, fmt.Errorf("referee: scan for veto: %w", err)
	}
	for _, e := range events {
		if e.Kind != ledger.KindRefereeAct || e.Actor != ActorHuman {
			continue
		}
		var vb vetoBody
		if err := json.Unmarshal(e.Body, &vb); err != nil {
			continue // not a veto body; skip.
		}
		if vb.Action == ActionVeto && vb.Team == p.Team && vb.ToVersion == p.ToVersion && vb.FromVersion == p.FromVersion {
			return true, nil
		}
	}
	return false, nil
}

// Approve records a KindRefereeAct "approve" event with actor "human": the
// positive counterpart to Veto, used when a change required referee sign-off
// before taking effect (the trigger — e.g. a large playbook diff held for
// approval — is task 12.2; here we implement the action and its recording).
// subject is a free-form label for what was approved (e.g. a promotion string
// or a diff identifier) so the ledger says what the human approved.
func (r *Referee) Approve(subject string) error {
	return r.record(ActionApprove, approveBody{Action: ActionApprove, Subject: subject})
}

// Rule implements gm.Referee. The GM calls it when a novel Red move raises a
// whistle (it has already recorded a KindWhistle event). Rule pauses the night
// (so the SSE stream freezes, Req 8.4) and blocks until a human supplies a
// ruling via Ruling, then records a KindRefereeAct "ruling" event (legal or
// illegal, actor "human", Req 7.7) and returns the corresponding gm.Ruling.
//
// Only one whistle can be pending at a time (the GM loop is single-threaded and
// blocks here until the ruling arrives). If a whistle is somehow already pending
// when Rule is called, the new call rejects the move to stay safe rather than
// racing a second handshake.
func (r *Referee) Rule(_ arena.View, mv gm.Move, _, _ int) gm.Ruling {
	w, ok := r.raiseWhistle(mv)
	if !ok {
		// A whistle is already pending; be conservative and reject.
		return gm.RuleReject
	}

	// Block until a Ruling resolves this whistle. The human input arrives from
	// another goroutine (HTTP handler or test) through Ruling.
	<-w.decided

	// Clear the whistle pause and read the decided ruling.
	r.mu.Lock()
	r.pendingWhistle = nil
	if r.paused {
		r.clearPauseLocked()
	}
	ruling := w.ruling
	defaulted := w.defaulted
	r.mu.Unlock()

	if defaulted {
		// No human ruled: the absent-referee default applied (Req 7.6). Record
		// it as a system default so the audit trail never claims a human acted.
		_ = r.recordEscalation(escalationBody{
			Action:    ActionEscalation,
			Kind:      EscalationNovelMove,
			Subject:   string(mv.Actor),
			Outcome:   OutcomeDefaultIllegal,
			Defaulted: true,
			Move:      moveSummaryFromMove(mv),
		})
		return ruling
	}

	legal := ruling == gm.RuleAllow
	// Record the ruling as a referee action (Req 7.7). The ruling has already
	// been decided by the human, so a recording error cannot change it; we keep
	// the gm.Referee contract (return the ruling) and rely on the local SQLite
	// ledger being healthy, which earlier writes in the night would have proven.
	_ = r.record(ActionRuling, rulingBody{
		Action: ActionRuling,
		Legal:  legal,
		Move:   moveSummaryFromMove(mv),
	})
	return ruling
}

// raiseWhistle installs a pending whistle and pauses the night, returning the
// handshake the GM will block on. It returns ok=false if a whistle is already
// pending (so the caller can refuse to race a second one).
func (r *Referee) raiseWhistle(mv gm.Move) (*whistle, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pendingWhistle != nil {
		return nil, false
	}
	w := &whistle{mv: mv, ruling: gm.RuleReject, decided: make(chan struct{})}
	r.pendingWhistle = w
	if !r.paused {
		r.paused = true
		r.resumed = make(chan struct{})
	}
	return w, true
}

// Ruling delivers the human's decision on the pending whistle (Req 7.3 path):
// legal=true allows the novel move, legal=false rejects it. It unblocks the GM
// goroutine waiting in Rule, which then records the ruling and resumes the
// night. Ruling returns an error if there is no whistle pending to rule on.
//
// The actual KindRefereeAct "ruling" event is recorded by Rule (on the GM
// goroutine) once it wakes, so the event is stamped with the position the GM
// held when it raised the whistle and sits in ledger order right after the
// KindWhistle event.
func (r *Referee) Ruling(legal bool) error {
	r.mu.Lock()
	w := r.pendingWhistle
	r.mu.Unlock()
	if w == nil {
		return errors.New("referee: no whistle pending to rule on")
	}
	ruling := gm.RuleReject
	if legal {
		ruling = gm.RuleAllow
	}
	w.once.Do(func() {
		w.ruling = ruling
		close(w.decided)
	})
	return nil
}

// DefaultPending resolves the pending whistle with the absent-referee default
// (Req 7.6): the novel move is ruled illegal. It is for a caller that has
// decided no human will answer (for example the serve driver after its
// documented no-viewer timeout). Unlike Ruling, the resolution is recorded with
// actor "system" and Defaulted=true, because no person decided. It returns an
// error if no whistle is pending. If a human Ruling already resolved the
// whistle, that ruling stands and DefaultPending changes nothing.
func (r *Referee) DefaultPending() error {
	r.mu.Lock()
	w := r.pendingWhistle
	r.mu.Unlock()
	if w == nil {
		return errors.New("referee: no whistle pending to default")
	}
	w.once.Do(func() {
		r.mu.Lock()
		w.ruling = gm.RuleReject
		w.defaulted = true
		r.mu.Unlock()
		close(w.decided)
	})
	return nil
}

// WhistlePending reports whether a novel move is currently awaiting a ruling.
// The UI (task 13.2) reads it to show the frozen "whistle down" state and keep
// the referee control endpoints reachable so a ruling can be issued.
func (r *Referee) WhistlePending() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pendingWhistle != nil
}

// record appends a KindRefereeAct event with actor "human" (Req 7.7) carrying
// the marshalled body. It stamps the event with the last GM position seen so
// the human action sits on the night's timeline. Referee actions describe a
// human decision, not a measured Arena outcome, so they are tagged inferred
// evidence (Req 4.3): the ledger notes they came from human input, not from
// authoritative world state.
func (r *Referee) record(action Action, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("referee: marshal %s body: %w", action, err)
	}
	r.mu.Lock()
	night, turn := r.night, r.turn
	r.mu.Unlock()
	_, err = r.store.Append(ledger.Event{
		Night:    night,
		Turn:     turn,
		Actor:    ActorHuman,
		Kind:     ledger.KindRefereeAct,
		Body:     raw,
		Evidence: ledger.EvidenceInferred,
	})
	if err != nil {
		return fmt.Errorf("referee: append %s: %w", action, err)
	}
	return nil
}

// --- ledger body shapes ---
//
// Every body carries the action tag plus the detail relevant to that action, so
// a ledger reader can decode a KindRefereeAct event by first reading "action"
// and then the rest. Struct-field order fixes JSON key order (encoding/json
// emits keys in field order), keeping the hash chain reproducible.

// pauseBody is the body of a pause or resume event.
type pauseBody struct {
	Action Action `json:"action"`
}

// vetoBody is the body of a veto event: which promotion was rejected.
type vetoBody struct {
	Action       Action     `json:"action"`
	Team         arena.Team `json:"team"`
	FromVersion  int        `json:"from_version"`
	ToVersion    int        `json:"to_version"`
	PromotionSeq uint64     `json:"promotion_seq,omitempty"`
}

// approveBody is the body of an approve event: what was approved.
type approveBody struct {
	Action  Action `json:"action"`
	Subject string `json:"subject"`
}

// rulingBody is the body of a ruling event: the referee's legal/illegal verdict
// on a novel move, and a summary of the move it ruled on.
type rulingBody struct {
	Action Action      `json:"action"`
	Legal  bool        `json:"legal"`
	Move   moveSummary `json:"move"`
}

// moveSummary is a compact, human-readable projection of the move a ruling
// concerned. It is not read by replay (replay re-applies KindMove events, not
// referee events); it is for the audit trail and commentary.
type moveSummary struct {
	Actor  arena.AgentID  `json:"actor"`
	Type   arena.MoveType `json:"type"`
	Target arena.NodeID   `json:"target,omitempty"`
	Kind   arena.ActKind  `json:"kind,omitempty"`
}

func moveSummaryFromMove(mv gm.Move) moveSummary {
	return moveSummary{Actor: mv.Actor, Type: mv.Type, Target: mv.Target, Kind: mv.Kind}
}
