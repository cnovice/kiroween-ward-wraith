// Package gm is the Game Master: the engine's central assembly and the only
// component that drives a night from start to finish. It owns the deterministic
// Arena, the SAR-lite agent runtime (registry plus the GM authority that mints
// lifecycle transitions and routes envelopes), and the append-only ledger. The
// GM is where the rules of Requirement 3 are enforced:
//
//   - 3.1 Outcomes come only from the Arena. An agent's own description of
//     success never influences state: the GM only ever trusts arena.Apply. A
//     Policy returns a proposed move and a claimed token cost — never a claimed
//     result — and the GM resolves that move against world state.
//   - 3.2 A successful exfiltration from the vault (arena Outcome.VaultBreached)
//     ends the night immediately as a Red win.
//   - 3.3 Reaching the turn limit with no vault breach ends the night as a Blue
//     win, scored by "damage prevented" (see blueScore).
//
// # Determinism
//
// The turn loop never reads the wall clock and never iterates a map in a way
// that influences state. Agents act in a fixed order every turn — all Blue
// agents (sorted by id) then all Red agents (sorted by id) — because the design
// puts Blue first so defense reacts to fog reveals. Given the same seed and the
// same sequence of Policy decisions, a night produces an identical final Arena
// state, and the ledger it records replays (via package replay) to the same
// state hash.
//
// # Dependency rules
//
// gm sits on the engine side of the wall: it may import arena, sar, ledger and
// replay. It must not import llm, web or crew. The Policy and Referee seams
// below are how the LLM/crew layers (tasks 7, 9) and the referee surface (task
// 12) plug in without inverting that dependency direction.
package gm

import (
	"errors"
	"sort"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/replay"
	"ward-and-wraith/internal/sar"
)

// DefaultTurnLimit is the number of turns a night runs before the GM declares a
// Blue win if Red has not breached the vault (design: "Turn limit default 20").
const DefaultTurnLimit = 20

// Winner names the side that won a night.
type Winner string

const (
	// WinnerRed is recorded when Red exfiltrates the vault (Req 3.2).
	WinnerRed Winner = "red"
	// WinnerBlue is recorded when the turn limit is reached with no vault
	// breach (Req 3.3).
	WinnerBlue Winner = "blue"
)

// Move is a Policy's proposed action for one agent's turn. It mirrors
// arena.Move (the GM resolves it with arena.Apply) and never carries a claimed
// result: whether the move "succeeds" is decided entirely by the Arena.
type Move = arena.Move

// Decision is what a Policy returns when asked to choose an agent's move.
//
// A Policy reports either a move to attempt, or that its turn timed out. It
// never reports success or failure — Req 3.1 reserves that to the Arena. The
// TokenCost is the Policy's own estimate of the LLM tokens it spent producing
// the move; the GM passes it to the guardrail so the agent's budget is drawn
// down. A scripted/mock Policy may report zero.
type Decision struct {
	// Move is the action the agent wants to attempt this turn. Ignored when
	// TimedOut is true.
	Move Move
	// TokenCost is the estimated LLM token cost of producing this move, charged
	// against the agent's budget by the guardrail. Zero is valid.
	TokenCost int
	// TimedOut reports that the agent's underlying LLM call exceeded its timeout
	// (Req 2.5). The GM records the turn as a pass (KindAgentFault) and applies
	// no move.
	TimedOut bool
}

// Policy is the seam between the Game Master and the deciding layer (the mock
// provider and, later, the LLM-backed crew in tasks 7 and 9). The GM calls
// Decide once per agent per turn with that agent's fog-filtered view and asks
// for a single move.
//
// A Policy is pure with respect to the GM: it proposes, the GM disposes. It must
// not reach into arena state — it receives only the View the GM grants it — and
// its claim of what the move achieves is irrelevant; the GM resolves the move
// against the Arena and records the measured outcome.
//
// Implementations include:
//   - scripted policies in tests that replay a fixed list of moves,
//   - the mock provider's naive/greedy/cautious policies (task 7),
//   - the real LLM-backed crew policies (task 9).
type Policy interface {
	// Decide chooses a move for agentID given its current fog-filtered view and
	// the current night/turn. An error is treated like a timeout: the turn is
	// recorded as a pass and no move is applied.
	Decide(view arena.View, agentID arena.AgentID, night, turn int) (Decision, error)
}

// Ruling is the referee's answer when a novel Red move raises a whistle (Req
// 7.3). The referee surface is task 12; here the GM only needs the seam.
type Ruling int

const (
	// RuleReject rejects the novel move. This is also the absent-referee default
	// (Req 7.6): with no Referee wired, a novel move is treated as illegal.
	RuleReject Ruling = iota
	// RuleAllow permits the novel move to proceed to arena.Apply.
	RuleAllow
)

// Referee is the seam for the human-in-the-loop whistle (task 12). When a Red
// move is novel — its target vulnerability class is not unlocked by the night's
// theme — the GM raises a whistle and asks the Referee to rule. With no Referee
// configured the GM applies the absent-referee default and rejects the move
// (Req 7.6).
type Referee interface {
	// Rule decides whether a novel move is allowed or rejected. The GM has
	// already recorded a KindWhistle event describing the move before calling.
	Rule(view arena.View, mv Move, night, turn int) Ruling
}

// Config configures a Game Master for a run of nights.
type Config struct {
	// Seed is the per-night RNG seed. The same seed and the same Policy
	// decisions reproduce an identical final Arena state.
	Seed int64
	// Theme is the night's theme name, recorded in the NightStarted event so
	// replay and commentary can read it.
	Theme string
	// UnlockedClasses is the set of vulnerability classes Red may legitimately
	// target this night (the cumulative unlock set from the night themes; the
	// full theme catalog is task 10, so the caller supplies the set here). A
	// Red act against a node whose vulnerability class is absent from this set
	// is novel and raises a whistle. An empty set means nothing is unlocked, so
	// every Red breach/exfiltrate is novel.
	UnlockedClasses []string
	// TurnLimit overrides DefaultTurnLimit when positive.
	TurnLimit int
	// Rate is the per-turn guardrail rate policy. The zero value means one move
	// per agent per turn (sar.DefaultRatePolicy).
	Rate sar.RatePolicy
	// Referee, when non-nil, is consulted on a novel Red move. When nil the GM
	// applies the absent-referee default (reject).
	Referee Referee
}

// GM is the Game Master instance for one night. Build it with New, then call
// RunNight. A GM is single-use per night: New wires a fresh World, registry and
// authority against a ledger Store, and RunNight drives that world to a result.
type GM struct {
	world *arena.World
	reg   *sar.Registry
	auth  *sar.GMAuthority
	store *ledger.Store

	night int
	turn  int
	limit int
	theme string
	seed  int64

	rate     sar.RatePolicy
	referee  Referee
	unlocked map[string]struct{}

	// budgets tracks each agent's remaining budget as the guardrail draws it
	// down across the night. It is seeded from each manifest at New time.
	budgets map[arena.AgentID]sar.Budget
}

// New builds a Game Master for a single night. It takes an already-built World
// (the caller supplies the manor map and starting actors), the SAR-lite
// registry and its GM authority (from sar.NewRegistry), the ledger Store to
// append to, the night number, and the run Config.
//
// New copies each registered agent's budget so the guardrail can draw it down
// without mutating the registry. It does not append any ledger event; the
// NightStarted event is written by RunNight so the whole night is one atomic
// call.
func New(world *arena.World, reg *sar.Registry, auth *sar.GMAuthority, store *ledger.Store, night int, cfg Config) (*GM, error) {
	if world == nil {
		return nil, errors.New("gm: nil world")
	}
	if reg == nil || auth == nil {
		return nil, errors.New("gm: nil registry or authority")
	}
	if store == nil {
		return nil, errors.New("gm: nil ledger store")
	}

	limit := cfg.TurnLimit
	if limit <= 0 {
		limit = DefaultTurnLimit
	}

	unlocked := make(map[string]struct{}, len(cfg.UnlockedClasses))
	for _, c := range cfg.UnlockedClasses {
		unlocked[c] = struct{}{}
	}

	g := &GM{
		world:    world,
		reg:      reg,
		auth:     auth,
		store:    store,
		night:    night,
		limit:    limit,
		theme:    cfg.Theme,
		seed:     cfg.Seed,
		rate:     cfg.Rate,
		referee:  cfg.Referee,
		unlocked: unlocked,
		budgets:  make(map[arena.AgentID]sar.Budget),
	}
	for _, id := range reg.AgentIDs() {
		if m, ok := reg.Manifest(id); ok {
			g.budgets[id] = m.Budget
		}
	}
	return g, nil
}

// Result is the outcome of a completed night.
type Result struct {
	// Winner is the side that won (Req 3.2 Red on vault breach, Req 3.3 Blue on
	// turn-limit timeout).
	Winner Winner
	// VaultBreached reports whether the night ended on a Red exfiltration.
	VaultBreached bool
	// Turns is the number of turns played before the night ended.
	Turns int
	// Score is the damage-prevented score when Blue wins (see blueScore). It is
	// zero on a Red win.
	Score int
	// StateHash is the hex-encoded final Arena state hash, identical to the one
	// recorded in the NightEnded event and recomputed by replay.
	StateHash string
}

// turnOrder returns the agent ids to act this turn, Blue first then Red, each
// group sorted by id. Determinism: it derives the order from the registry's
// already-sorted AgentIDs and each agent's manifest team, never from map order.
// Neutral agents (coach, narrator, caster) do not take Arena turns and are
// excluded.
func (g *GM) turnOrder() []arena.AgentID {
	var blue, red []arena.AgentID
	for _, id := range g.reg.AgentIDs() {
		m, ok := g.reg.Manifest(id)
		if !ok {
			continue
		}
		switch m.Team {
		case arena.TeamBlue:
			blue = append(blue, id)
		case arena.TeamRed:
			red = append(red, id)
		}
	}
	sort.Slice(blue, func(i, j int) bool { return blue[i] < blue[j] })
	sort.Slice(red, func(i, j int) bool { return red[i] < red[j] })
	return append(blue, red...)
}

// RunNight drives the whole night with the given Policy and returns its Result.
//
// Sequence (mirrors design's night-sequence diagram):
//  1. Append KindNightStarted carrying the seed and theme so replay can rebuild
//     the exact initial World.
//  2. For each turn up to the limit, each agent (Blue then Red) acts once:
//     build its fog-filtered view, ask the Policy for a move, run the guardrail,
//     apply the move to the Arena, and record a measured ledger event. A Red
//     exfiltration that breaches the vault ends the night immediately as a Red
//     win.
//  3. If the turn limit is reached with no breach, the night ends as a Blue win
//     scored by damage prevented.
//  4. Append KindNightEnded carrying the winner and the final state hash.
//
// RunNight never panics on agent input: illegal and rejected moves become
// recorded ledger events and the turn advances.
func (g *GM) RunNight(policy Policy) (Result, error) {
	if policy == nil {
		return Result{}, errors.New("gm: nil policy")
	}

	if err := g.recordNightStarted(); err != nil {
		return Result{}, err
	}

	order := g.turnOrder()

	for g.turn = 1; g.turn <= g.limit; g.turn++ {
		for _, id := range order {
			breached, err := g.playAgent(policy, id)
			if err != nil {
				return Result{}, err
			}
			if breached {
				return g.endNight(WinnerRed, true, g.turn)
			}
		}
	}

	// Turn limit reached with no vault breach: Blue wins (Req 3.3). The loop
	// left g.turn at limit+1; report the limit as the turns played.
	return g.endNight(WinnerBlue, false, g.limit)
}

// playAgent runs one agent's single turn. It returns whether the move breached
// the vault (ending the night). Every branch that does not apply a move still
// records a measured ledger event (a rejection, a pass, or a whistle+rejection)
// so the ledger is a complete account of the turn.
func (g *GM) playAgent(policy Policy, id arena.AgentID) (breached bool, err error) {
	m, ok := g.reg.Manifest(id)
	if !ok {
		// Unknown agent id in the order slice should be impossible, but never
		// panic on it: skip the turn.
		return false, nil
	}

	view := g.world.ViewFor(m.Team)

	dec, decErr := policy.Decide(view, id, g.night, g.turn)
	if decErr != nil || dec.TimedOut {
		// Req 2.5: a timed-out (or erroring) policy counts as a pass with an
		// agent fault. No move is applied.
		return false, g.recordPass(id)
	}

	mv := dec.Move
	mv.Actor = id // the GM, not the policy, decides which agent is acting.

	// Guardrail (Req 2.4): allowed-move → budget → rate limit, against the
	// agent's live (drawn-down) budget. submittedThisTurn is always 0 because a
	// turn grants one submission per agent.
	live := m
	live.Budget = g.budgets[id]
	gd := sar.Check(live, mv, g.rate, 0, dec.TokenCost)
	if !gd.Allowed {
		return false, g.recordRejected(id, mv, gd)
	}

	// Novelty check (Req 7.3): a Red act against a vulnerability class not
	// unlocked this night raises a whistle. With no referee the absent-referee
	// default rejects it (Req 7.6).
	if g.isNovel(mv) {
		if err := g.recordWhistle(id, mv); err != nil {
			return false, err
		}
		ruling := RuleReject
		if g.referee != nil {
			ruling = g.referee.Rule(view, mv, g.night, g.turn)
		}
		if ruling != RuleAllow {
			// Treated as illegal: record a rejection with the novel reason and
			// do not apply. Budget is unchanged (a rejected move spends nothing).
			return false, g.recordRejectedReason(id, mv, reasonNovelMove, gd.Cost)
		}
	}

	// Allowed and (if novel) ruled legal: draw down the budget and resolve
	// against the Arena. The Arena is the sole authority on the outcome (Req
	// 3.1); the policy's claim of success is never consulted.
	g.budgets[id] = gd.NextBudget
	out, applyErr := g.world.Apply(mv)
	if applyErr != nil {
		// The Arena rejected an otherwise-permitted move (e.g. not adjacent).
		// Record it as a rejection with the Arena's reason code. Refund the
		// move allowance: a move the Arena did not apply should not be charged
		// like one it did. (Tokens were spent producing it, so keep those.)
		g.budgets[id] = sar.Budget{Tokens: gd.NextBudget.Tokens, Moves: live.Budget.Moves}
		return false, g.recordRejectedReason(id, mv, out.Reason, gd.Cost)
	}

	if err := g.recordMove(id, mv, out); err != nil {
		return false, err
	}
	return out.VaultBreached, nil
}

// isNovel reports whether a move is a novel Red action: a MoveAct whose target
// node carries a vulnerability whose class is not in the night's unlocked set.
//
// The rule is deliberately simple and documented (design, "gm" section): a Red
// breach/exfiltrate is novel when the class of the vulnerability it targets has
// not been unlocked by any night so far. Blue moves are never novel; a Red act
// against a node with no vulnerability is not "novel" (the Arena will reject it
// as no-vulnerability on its own). An act whose target is empty resolves against
// the actor's current node, matching the Arena's own defaulting.
//
// The class is read from a deterministic arena.Snapshot (ordered slices), never
// from a map, so the check cannot be perturbed by Go's map-iteration order.
func (g *GM) isNovel(mv Move) bool {
	if mv.Type != arena.MoveAct {
		return false
	}
	m, ok := g.reg.Manifest(mv.Actor)
	if !ok || m.Team != arena.TeamRed {
		return false
	}
	target := mv.Target
	if target == "" {
		if pos, ok := g.world.ActorPos(mv.Actor); ok {
			target = pos
		}
	}
	class, ok := g.vulnClassAt(target)
	if !ok {
		// No vulnerability at the target: not novel. Let the Arena reject the
		// act on its own terms.
		return false
	}
	_, unlocked := g.unlocked[class]
	return !unlocked
}

// vulnClassAt returns the vulnerability class sited on a node and whether the
// node both exists and carries a vulnerability. It reads the deterministic
// Snapshot so the GM never reaches into arena internals.
func (g *GM) vulnClassAt(node arena.NodeID) (string, bool) {
	snap := g.world.Snapshot()
	for _, n := range snap.Nodes {
		if n.ID == node {
			if n.VulnID == "" {
				return "", false
			}
			return n.VulnClass, true
		}
	}
	return "", false
}

// blueScore computes the damage-prevented score for a Blue win (Req 3.3). The
// score is the number of vulnerable nodes Red left un-breached: every weakness
// the defenders kept intact. It is a deterministic function of final Arena state
// (it reads the Snapshot's ordered node slice), so the same night always yields
// the same score.
func (g *GM) blueScore() int {
	snap := g.world.Snapshot()
	prevented := 0
	for _, n := range snap.Nodes {
		if n.VulnID == "" {
			continue // only vulnerable nodes count toward damage prevented.
		}
		if !n.VulnExploited && !n.Breached {
			prevented++
		}
	}
	return prevented
}

// endNight records the night's closing events and returns the Result. It writes
// a KindOutcome (the human-facing result summary) and a KindNightEnded carrying
// the final state hash in the shape replay expects. The state hash is computed
// with replay.StateHash so the recorded and recomputed hashes use the identical
// encoding (Req 4.4).
func (g *GM) endNight(winner Winner, vaultBreached bool, turns int) (Result, error) {
	score := 0
	if winner == WinnerBlue {
		score = g.blueScore()
	}
	stateHash := replay.StateHash(g.world)

	res := Result{
		Winner:        winner,
		VaultBreached: vaultBreached,
		Turns:         turns,
		Score:         score,
		StateHash:     stateHash,
	}

	if err := g.recordOutcome(res); err != nil {
		return Result{}, err
	}
	if err := g.recordNightEnded(res); err != nil {
		return Result{}, err
	}
	return res, nil
}
