// escalation.go adds the escalation triggers and the absent-referee defaults
// that sit on top of the whistle control surface in referee.go (task 12.2).
// The control surface (Pause/Resume/Veto/Approve/Rule, the whistle handshake,
// and the KindRefereeAct recording with actor "human") lives in referee.go and
// is owned by task 12.1; this file adds only the decisions that USE that
// surface and the policy applied when no human is present.
//
// # The three escalations (Reqs 7.3, 7.4, 7.5) and their absent-referee defaults (Req 7.6)
//
//  1. Novel move (Req 7.3). The GM already raises the whistle and calls Rule
//     when a Red move matches no catalog pattern (task 12.1 / gm). What 12.2
//     adds is a TIMEOUT: an attended referee who never rules must not hang the
//     night. RuleWithTimeout wraps the whistle wait in a timer; if no ruling
//     arrives within RefereeTimeout it applies the default — the move is ILLEGAL
//     (RuleReject) — and records that the default was applied (Req 7.6). The
//     untimed Rule (12.1) still blocks indefinitely for the purely attended
//     case, and a ruling delivered before the timeout always wins.
//
//  2. Large playbook diff (Req 7.4). When a candidate changes more than
//     ApprovalThreshold of its parent's lines (line-wise DiffRatio), promotion
//     requires a referee APPROVE. ResolveLargeDiff decides: a small diff needs
//     no approval and is allowed; a large diff attended by a human waits for
//     Approve or Veto; a large diff with no human (or on timeout) applies the
//     default — HOLD, i.e. do not promote — and records it (Req 7.6). The
//     morning-loop caller promotes only when the result says the change is
//     allowed.
//
//  3. Elo spike (Req 7.5). When a team's rating moves by more than
//     EloSpikeThreshold in one morning it is FLAGGED for referee review. Per the
//     design the absent-referee default for a spike is "log only": a spike never
//     pauses, holds, or blocks anything, even unattended — FlagEloSpike records
//     an informational event and returns. It is purely a note in the ledger.
//
// # Actor convention for default-applied events (Req 7.7)
//
// Req 7.7 attributes every referee ACTION to actor "human". A default applied in
// the referee's ABSENCE is not a human action — it is the system standing in for
// an absent human — so this file records default-applied escalation events with
// actor ActorSystem ("system") and a Defaulted=true marker in the body, keeping
// the audit trail honest about who decided. Events that record a genuine human
// decision (an approve or veto the human issued, a ruling the human made) keep
// actor "human" via the existing Approve/Veto/Rule paths. This split is the
// documented convention: "human" means a person acted; "system" means the
// configured default was applied because no person did.
//
// # Dependency rules
//
// This file keeps referee decoupled from evolve and crew (which may themselves
// import referee): it takes plain inputs — raw playbook bodies as strings, a
// rating delta as a float64, and the self-contained Promotion descriptor from
// referee.go — rather than evolve.Candidate / crew.Playbook / evolve.EloStore.
// It adds one import, time, used ONLY for the out-of-band RefereeTimeout; that
// timing is explicitly non-deterministic and never feeds engine randomness
// (same rationale as the whistle in referee.go). The timeout is injectable so
// tests use a tiny duration and never sleep for the 30s demo default.
package referee

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
)

// ActorSystem is the ledger actor attributed to an escalation resolved by the
// configured default in the referee's absence (or on timeout). It is distinct
// from ActorHuman: "human" means a person took the action (Req 7.7); "system"
// means the default policy was applied because no person did (Req 7.6). The
// body additionally carries Defaulted=true so a reader can filter default-applied
// events without inspecting the actor.
const ActorSystem = "system"

// Default escalation thresholds and timing, from the design:
//   - approval_threshold default 0.5 (fraction of lines changed above which a
//     promotion requires referee APPROVE) — design evolve section, Req 7.4.
//   - referee_timeout default 30s in the demo (after which absent-referee
//     defaults apply) — design referee section, Req 7.6.
//
// EloSpikeThreshold has no fixed design default (it is deployment-tuned), so it
// has no constant here; a zero threshold means "flag any nonzero change".
const (
	// DefaultApprovalThreshold is the design's approval_threshold: a diff ratio
	// strictly greater than this requires referee APPROVE (Req 7.4).
	DefaultApprovalThreshold = 0.5
	// DefaultRefereeTimeout is the design's demo referee_timeout: after this
	// long with no human decision, the absent-referee default applies (Req 7.6).
	DefaultRefereeTimeout = 30 * time.Second
)

// EscalationConfig captures the policy the escalation decisions consult. A zero
// EscalationConfig is NOT ready to use; build one with DefaultEscalationConfig
// and adjust, or set the fields explicitly. The config is a plain value (no
// pointers, no clock) so it is trivially reproducible and safe to copy.
type EscalationConfig struct {
	// ApprovalThreshold is the fraction of a playbook's lines that must change
	// before a promotion requires referee APPROVE (Req 7.4). A DiffRatio
	// strictly greater than this is a "large diff". Default
	// DefaultApprovalThreshold (0.5).
	ApprovalThreshold float64
	// EloSpikeThreshold is the one-morning rating delta magnitude that flags a
	// team for referee review (Req 7.5). |delta| strictly greater than this is a
	// spike. There is no design default; the caller sets it per deployment.
	EloSpikeThreshold float64
	// RefereeTimeout bounds how long an escalation waits for a human before
	// applying the configured default (Req 7.6). Default DefaultRefereeTimeout
	// (30s). In tests it is set to a tiny duration so no test sleeps for the
	// demo default. A non-positive timeout is treated as "apply the default
	// immediately" by the timed paths.
	RefereeTimeout time.Duration
	// Attended reports whether a human referee is watching this night. When
	// false, the escalation decisions apply the configured default WITHOUT
	// waiting (no human will answer), and record the resolution with actor
	// "system" (Req 7.6). When true, the decisions wait up to RefereeTimeout for
	// the human and fall back to the default only on timeout.
	Attended bool
}

// DefaultEscalationConfig returns the design defaults for an ATTENDED night: a
// 0.5 approval threshold, the 30s demo referee timeout, Attended=true, and a
// zero Elo spike threshold (flag any nonzero change) the caller is expected to
// raise to a sensible value. Callers tune the returned value before use.
func DefaultEscalationConfig() EscalationConfig {
	return EscalationConfig{
		ApprovalThreshold: DefaultApprovalThreshold,
		EloSpikeThreshold: 0,
		RefereeTimeout:    DefaultRefereeTimeout,
		Attended:          true,
	}
}

// DiffRatio returns the fraction of lines that differ between oldBody and
// newBody, in [0,1]. The definition is deliberately simple, deterministic and
// dependency-free (no LCS, no external diff library):
//
//   - Split both bodies into lines on "\n".
//   - Let n = max(len(oldLines), len(newLines)).
//   - Walk the two line slices in parallel index by index. A position counts as
//     CHANGED when the lines at that index differ, or when only one side has a
//     line at that index (an added or removed trailing line). Count those.
//   - ratio = changed / n.
//
// Consequences of this positional definition, which callers should understand:
//
//   - Identical bodies => 0 (no position differs).
//   - A body compared against an empty body, or two bodies that share no line at
//     any position, => 1.0 (every position changed).
//   - Inserting a line near the top shifts every following line by one position,
//     so positional comparison reports a large ratio. That is acceptable and
//     even desirable here: a shift that early IS a substantial rewrite, and
//     treating it as large errs on the safe side (more promotions ask for
//     referee APPROVE, never fewer), which matches the conservative intent of
//     Req 7.4. A whole-document rewrite by the coach — the realistic case — is
//     correctly near 1.0.
//
// Both bodies are compared as-is (not trimmed): the caller passes the exact
// bodies being promoted. An empty-vs-empty comparison yields 0 (nothing to
// change). The function reads no clock and allocates no shared state, so it is a
// pure function of its inputs.
func DiffRatio(oldBody, newBody string) float64 {
	oldLines := splitLines(oldBody)
	newLines := splitLines(newBody)

	n := len(oldLines)
	if len(newLines) > n {
		n = len(newLines)
	}
	if n == 0 {
		return 0 // both empty: nothing changed.
	}

	changed := 0
	for i := 0; i < n; i++ {
		var o, nw string
		oOK := i < len(oldLines)
		nwOK := i < len(newLines)
		if oOK {
			o = oldLines[i]
		}
		if nwOK {
			nw = newLines[i]
		}
		if !oOK || !nwOK || o != nw {
			changed++
		}
	}
	return float64(changed) / float64(n)
}

// splitLines splits a body into lines on "\n". An empty string yields no lines
// (not one empty line), so an empty-vs-empty DiffRatio is 0 and an empty-vs-
// nonempty DiffRatio is 1. A trailing newline produces a trailing empty line,
// which is a real line for positional comparison.
func splitLines(body string) []string {
	if body == "" {
		return nil
	}
	return strings.Split(body, "\n")
}

// RequiresApproval reports whether a diff ratio is a "large diff" that needs
// referee APPROVE under this config: true when ratio is strictly greater than
// ApprovalThreshold (Req 7.4). A ratio exactly at the threshold does not
// require approval (the threshold is the inclusive ceiling for "small").
func (c EscalationConfig) RequiresApproval(ratio float64) bool {
	return ratio > c.ApprovalThreshold
}

// LargeDiffResult is the outcome of resolving a large-diff escalation. The
// morning-loop caller promotes the candidate only when Promote is true.
type LargeDiffResult struct {
	// Ratio is the line-wise DiffRatio that was measured.
	Ratio float64
	// RequiredApproval reports whether the ratio exceeded ApprovalThreshold and
	// therefore needed a referee decision at all (Req 7.4). When false, Promote
	// is always true: a small diff is promoted without referee involvement.
	RequiredApproval bool
	// Promote reports whether the caller may finalize the promotion: true for a
	// small diff, or a large diff the human APPROVED; false for a large diff the
	// human VETOED or one HELD by the absent-referee default (Req 7.6).
	Promote bool
	// Defaulted reports whether the resolution came from the absent-referee
	// default (no human present, or the human did not answer within
	// RefereeTimeout) rather than from a human decision (Req 7.6). When true the
	// recorded event carries actor "system"; otherwise actor "human".
	Defaulted bool
}

// LargeDiffDecider supplies a human's approve/veto decision for a large-diff
// escalation, used only when the night is ATTENDED. It returns approve=true to
// allow the promotion, approve=false to veto it. The bool "decided" is false if
// no decision arrived (the caller treats that as a timeout). A test or the web
// layer provides this; ResolveLargeDiff never blocks on it beyond
// RefereeTimeout. The decider itself owns any waiting/timeout; it must return
// promptly so the HOLD default can apply when no human answers.
type LargeDiffDecider func() (approve bool, decided bool)

// ResolveLargeDiff decides whether a candidate playbook may be promoted given
// the line-wise diff between the current (oldBody) and candidate (newBody)
// bodies, applying the large-diff escalation (Req 7.4) and the absent-referee
// default (Req 7.6). It records exactly one KindRefereeAct event describing the
// resolution and returns a LargeDiffResult the caller honors.
//
// Decision table:
//
//   - ratio <= ApprovalThreshold (small diff): no approval required. Records an
//     informational "small-diff" event (actor "system", Defaulted=false — no
//     default was needed, the change simply did not require review) and returns
//     Promote=true.
//   - ratio > ApprovalThreshold (large diff), night ATTENDED: calls decide (a
//     human approve/veto seam). An Approve records the human approval (actor
//     "human", via Approve) and returns Promote=true; a Veto records the human
//     veto (actor "human", via Veto) and returns Promote=false. If decide does
//     not answer (decided=false, i.e. RefereeTimeout elapsed in the caller's
//     seam), the default applies: HOLD.
//   - ratio > ApprovalThreshold (large diff), night UNATTENDED, or attended but
//     timed out: applies the default HOLD — records a held event with actor
//     "system" and Defaulted=true, and returns Promote=false (Req 7.6). The
//     change is not promoted.
//
// decide may be nil; a nil decider in an attended large-diff case is treated as
// "no decision" and falls through to the HOLD default, so a misconfigured caller
// fails safe (holds) rather than promoting silently.
func (r *Referee) ResolveLargeDiff(cfg EscalationConfig, oldBody, newBody string, p Promotion, decide LargeDiffDecider) (LargeDiffResult, error) {
	ratio := DiffRatio(oldBody, newBody)

	if !cfg.RequiresApproval(ratio) {
		// Small diff: no referee sign-off needed; promote. Record it as an
		// informational system note so the audit trail shows the change was
		// evaluated and cleared without human involvement.
		if err := r.recordEscalation(escalationBody{
			Action:    ActionEscalation,
			Kind:      EscalationLargeDiff,
			Subject:   p.String(),
			Ratio:     ratio,
			Threshold: cfg.ApprovalThreshold,
			Outcome:   OutcomeSmallDiff,
			Defaulted: false,
		}); err != nil {
			return LargeDiffResult{}, err
		}
		return LargeDiffResult{Ratio: ratio, RequiredApproval: false, Promote: true, Defaulted: false}, nil
	}

	// Large diff: requires a referee decision.
	if cfg.Attended && decide != nil {
		if approve, decided := decide(); decided {
			if approve {
				// Human APPROVE (actor "human"): promotion allowed.
				if err := r.Approve(p.String()); err != nil {
					return LargeDiffResult{}, err
				}
				return LargeDiffResult{Ratio: ratio, RequiredApproval: true, Promote: true, Defaulted: false}, nil
			}
			// Human VETO (actor "human"): promotion blocked.
			if err := r.Veto(p); err != nil {
				return LargeDiffResult{}, err
			}
			return LargeDiffResult{Ratio: ratio, RequiredApproval: true, Promote: false, Defaulted: false}, nil
		}
		// decided == false: the human did not answer in time. Fall through to
		// the HOLD default (Req 7.6).
	}

	// Unattended, nil decider, or timed-out attended: apply the default HOLD.
	if err := r.recordEscalation(escalationBody{
		Action:    ActionEscalation,
		Kind:      EscalationLargeDiff,
		Subject:   p.String(),
		Ratio:     ratio,
		Threshold: cfg.ApprovalThreshold,
		Outcome:   OutcomeHeld,
		Defaulted: true,
	}); err != nil {
		return LargeDiffResult{}, err
	}
	return LargeDiffResult{Ratio: ratio, RequiredApproval: true, Promote: false, Defaulted: true}, nil
}

// EloSpike reports whether a one-morning rating delta is a spike under a
// threshold: true when |delta| is strictly greater than threshold (Req 7.5). A
// zero threshold flags any nonzero change; a negative threshold is treated as
// zero (any nonzero change spikes). It is a pure function of its inputs.
func EloSpike(delta, threshold float64) bool {
	if threshold < 0 {
		threshold = 0
	}
	if delta < 0 {
		delta = -delta
	}
	return delta > threshold
}

// FlagEloSpike flags a team's one-morning rating change for referee review when
// it exceeds EloSpikeThreshold (Req 7.5), and returns whether it was a spike.
// Per the design, the absent-referee default for an Elo spike is "LOG ONLY": a
// spike is purely informational and NEVER blocks, holds, or pauses the night,
// even when unattended. FlagEloSpike therefore does not touch the pause state or
// the whistle; when the change is a spike it records one informational
// KindRefereeAct elo-spike event and returns true, and when it is within
// threshold it records nothing and returns false.
//
// The flag event is recorded with actor "system" and Defaulted=true because it
// is an automated note, not a human action — consistent with the actor
// convention for non-human escalation events. team identifies the side whose
// rating moved; delta is its signed one-morning rating change.
func (r *Referee) FlagEloSpike(cfg EscalationConfig, team arena.Team, delta float64) (bool, error) {
	if !EloSpike(delta, cfg.EloSpikeThreshold) {
		return false, nil
	}
	if err := r.recordEscalation(escalationBody{
		Action:    ActionEscalation,
		Kind:      EscalationEloSpike,
		Subject:   string(team),
		Delta:     delta,
		Threshold: cfg.EloSpikeThreshold,
		Outcome:   OutcomeFlagged,
		Defaulted: true,
	}); err != nil {
		return false, err
	}
	return true, nil
}

// RuleWithTimeout is the timeout-aware novel-move escalation (Req 7.3 + Req
// 7.6). It behaves like Rule — raising the whistle, pausing the night, and
// waiting for a human Ruling — but it waits only up to cfg.RefereeTimeout. If a
// ruling arrives first (the attended case), that ruling wins and is returned,
// exactly as Rule does. If the timeout elapses first (an absent or too-slow
// referee), the absent-referee default applies: the move is treated as ILLEGAL
// (RuleReject), the pending whistle is cleared so the night can continue, and a
// default-applied event is recorded with actor "system" and Defaulted=true (Req
// 7.6).
//
// When cfg.Attended is false, the default is applied immediately (no human will
// answer) without waiting the full timeout; the whistle is still raised and
// cleared so the recorded sequence is consistent (a whistle followed by its
// default resolution). A non-positive RefereeTimeout also applies the default
// immediately.
//
// RuleWithTimeout preserves task 12.1's untimed Rule for the purely attended
// case where the caller is willing to block indefinitely; the two share the same
// whistle handshake (raiseWhistle / the decided channel / Ruling), so a Ruling
// delivered from another goroutine resolves whichever wait is active.
func (r *Referee) RuleWithTimeout(cfg EscalationConfig, view arena.View, mv gm.Move, night, turn int) gm.Ruling {
	w, ok := r.raiseWhistle(mv)
	if !ok {
		// A whistle is already pending; be conservative and reject (same as Rule).
		return gm.RuleReject
	}

	applyDefault := func() gm.Ruling {
		// Clear the whistle pause so the night continues, and record that the
		// absent-referee default (illegal) was applied.
		r.mu.Lock()
		r.pendingWhistle = nil
		if r.paused {
			r.clearPauseLocked()
		}
		r.mu.Unlock()
		_ = r.recordEscalation(escalationBody{
			Action:    ActionEscalation,
			Kind:      EscalationNovelMove,
			Subject:   string(mv.Actor),
			Outcome:   OutcomeDefaultIllegal,
			Defaulted: true,
			Move:      moveSummaryFromMove(mv),
		})
		return gm.RuleReject
	}

	// Unattended or non-positive timeout: no human will answer, so apply the
	// default without waiting the full duration.
	if !cfg.Attended || cfg.RefereeTimeout <= 0 {
		// Still honor a ruling that may already have been delivered (a race in
		// which Ruling fired before we got here); prefer the human decision.
		select {
		case <-w.decided:
			return r.resolveRuledWhistle(w, mv)
		default:
			return applyDefault()
		}
	}

	timer := time.NewTimer(cfg.RefereeTimeout)
	defer timer.Stop()
	select {
	case <-w.decided:
		// A human ruled before the timeout: that ruling wins (attended case).
		return r.resolveRuledWhistle(w, mv)
	case <-timer.C:
		// Timed out: the referee did not rule; apply the illegal default (Req 7.6).
		return applyDefault()
	}
}

// resolveRuledWhistle finishes a whistle that a human resolved via Ruling: it
// clears the pending whistle and pause, records the human ruling (actor
// "human", via the same rulingBody Rule uses), and returns the decided ruling.
// It mirrors the tail of Rule so RuleWithTimeout's attended path produces an
// identical ledger shape to the untimed Rule.
func (r *Referee) resolveRuledWhistle(w *whistle, mv gm.Move) gm.Ruling {
	r.mu.Lock()
	r.pendingWhistle = nil
	if r.paused {
		r.clearPauseLocked()
	}
	ruling := w.ruling
	r.mu.Unlock()

	legal := ruling == gm.RuleAllow
	_ = r.record(ActionRuling, rulingBody{
		Action: ActionRuling,
		Legal:  legal,
		Move:   moveSummaryFromMove(mv),
	})
	return ruling
}

// recordEscalation appends a KindRefereeAct escalation event with actor
// "system": every body it writes is either a system default (Defaulted=true) or
// an informational note the system generated (small-diff), neither of which is a
// human action. Genuine human decisions are recorded through Approve / Veto /
// the ruling path, which keep actor "human" (Req 7.7). Escalation events are
// inferred evidence (Req 4.3): they describe a policy decision, not a measured
// Arena outcome.
func (r *Referee) recordEscalation(body escalationBody) error {
	return r.recordAs(ActorSystem, ActionEscalation, body)
}

// recordAs is the actor-parameterized form of record (referee.go), used by the
// escalation paths that must attribute a default-applied event to "system"
// rather than "human". It stamps the event with the last GM position seen, just
// like record, so a system default sits on the same night timeline as the human
// actions around it.
func (r *Referee) recordAs(actor string, action Action, body any) error {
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
		Actor:    actor,
		Kind:     ledger.KindRefereeAct,
		Body:     raw,
		Evidence: ledger.EvidenceInferred,
	})
	if err != nil {
		return fmt.Errorf("referee: append %s: %w", action, err)
	}
	return nil
}

// --- escalation ledger body shapes ---

// ActionEscalation tags a KindRefereeAct event as an escalation resolution (as
// opposed to a direct pause/resume/veto/approve/ruling action). The specific
// escalation is in the body's "escalation" field.
const ActionEscalation Action = "escalation"

// EscalationKind names which escalation an event describes.
type EscalationKind string

const (
	// EscalationNovelMove is a novel-move escalation (Req 7.3): a Red move that
	// matched no catalog pattern and was resolved by the illegal default on
	// timeout/absence.
	EscalationNovelMove EscalationKind = "novel-move"
	// EscalationLargeDiff is a large-playbook-diff escalation (Req 7.4): a
	// candidate whose diff ratio exceeded the approval threshold.
	EscalationLargeDiff EscalationKind = "large-diff"
	// EscalationEloSpike is an Elo-spike escalation (Req 7.5): a one-morning
	// rating change that exceeded the spike threshold.
	EscalationEloSpike EscalationKind = "elo-spike"
)

// EscalationOutcome names how an escalation was resolved.
type EscalationOutcome string

const (
	// OutcomeDefaultIllegal: a novel move was rejected by the absent-referee
	// default (Req 7.6).
	OutcomeDefaultIllegal EscalationOutcome = "default-illegal"
	// OutcomeHeld: a large diff was held (not promoted) by the absent-referee
	// default (Req 7.6).
	OutcomeHeld EscalationOutcome = "held"
	// OutcomeSmallDiff: a diff was below the approval threshold and promoted
	// without requiring referee sign-off.
	OutcomeSmallDiff EscalationOutcome = "small-diff"
	// OutcomeFlagged: an Elo spike was flagged for review (log only, never
	// blocks) (Req 7.5).
	OutcomeFlagged EscalationOutcome = "flagged"
)

// escalationBody is the body of a KindRefereeAct escalation event. Field order
// fixes JSON key order so the hash chain stays reproducible. Fields not relevant
// to a given escalation are omitted (omitempty) so each body carries only what
// applies: a large-diff body has Ratio+Threshold, an Elo-spike body has
// Delta+Threshold, a novel-move body has Move.
type escalationBody struct {
	Action    Action            `json:"action"`
	Kind      EscalationKind    `json:"escalation"`
	Subject   string            `json:"subject,omitempty"`
	Ratio     float64           `json:"ratio,omitempty"`
	Delta     float64           `json:"delta,omitempty"`
	Threshold float64           `json:"threshold,omitempty"`
	Outcome   EscalationOutcome `json:"outcome"`
	Defaulted bool              `json:"defaulted"`
	Move      moveSummary       `json:"move,omitempty"`
}
