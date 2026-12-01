// Package evolve implements the morning loop: it reads a completed night from
// the ledger and turns it into material a coach can learn from.
//
// This is where a night stops being a stream of events and becomes a story each
// team can act on. Debrief walks the recorded ledger for one night and
// accumulates, per team, what that team tried, what the Arena allowed, what it
// achieved, and what the referee had to rule on. The result feeds the coach
// (task 11.2), which rewrites a playbook from it, and it is rich enough that
// commentary can read it back as a recap.
//
// Two design constraints shape this file:
//
//   - Determinism. The engine and everything derived from it must be a pure
//     function of the ledger's bytes. Debrief iterates events in Seq order and
//     emits any list output (rejection reasons) in a stable, sorted form, so
//     debriefing the same ledger twice yields byte-identical summaries. Nothing
//     reads the wall clock.
//   - Decoupling. Debrief attributes an event to a team through a caller-
//     supplied resolver (teamOf), not by parsing agent-id prefixes. The GM owns
//     the agent→team mapping; passing it in keeps evolve from baking an id
//     naming convention into the engine. Debrief decodes the ledger bodies
//     directly (via the replay transport types) rather than importing gm, to
//     keep coupling low.
//
// evolve may import engine packages (arena, ledger, replay). It must not import
// web.
package evolve

import (
	"encoding/json"
	"fmt"
	"sort"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/replay"
)

// RejectionReason pairs a machine-stable rejection code with how many times it
// occurred during the night. Summaries carry these sorted so the output is
// deterministic and a coach can see which mistakes a team made most.
type RejectionReason struct {
	// Reason is the machine-stable code recorded on the KindRejected event,
	// e.g. "not-adjacent", "no-vulnerability", "budget-exhausted", "novel-move".
	Reason string `json:"reason"`
	// Count is how many rejections carried this reason.
	Count int `json:"count"`
}

// Summary is one team's account of a single night, distilled from the ledger.
// It is the coach's raw material (task 11.2) and a commentary recap source: it
// says whether the team won, how hard it pushed (moves attempted vs applied),
// where it got blocked (rejections by reason), what it accomplished (breaches,
// and for Red whether it exfiltrated the vault), and whether any of its moves
// were novel enough to draw a whistle.
type Summary struct {
	// Team is the side this summary describes.
	Team arena.Team `json:"team"`
	// Won reports whether this team won the night (derived from the recorded
	// winner). Both teams can be non-winners if the night ended without a
	// winner (e.g. turn limit with no breach and the ledger records none).
	Won bool `json:"won"`
	// Wins is 1 when this team won the night, else 0. Kept as a count so a
	// caller can sum summaries across nights.
	Wins int `json:"wins"`
	// Losses is 1 when the other team won the night, else 0.
	Losses int `json:"losses"`
	// MovesAttempted counts every turn this team's agents initiated that the GM
	// recorded as either an applied move or a rejection (applied + rejected).
	MovesAttempted int `json:"moves_attempted"`
	// MovesApplied counts the moves the Arena accepted and applied for this
	// team (KindMove events attributed to it).
	MovesApplied int `json:"moves_applied"`
	// MovesRejected counts the KindRejected events attributed to this team.
	MovesRejected int `json:"moves_rejected"`
	// Rejections lists this team's rejection reasons with counts, sorted by
	// descending count then reason for deterministic, readable output.
	Rejections []RejectionReason `json:"rejections,omitempty"`
	// BreachesAchieved counts moves by this team that breached a node
	// (an applied act whose outcome reported a "breached" change).
	BreachesAchieved int `json:"breaches_achieved"`
	// BreachesSuffered counts breaches the other team achieved against the
	// manor this team was defending. For Blue this is Red's breach count; for
	// Red it is Blue's (normally zero, since only Red breaches).
	BreachesSuffered int `json:"breaches_suffered"`
	// VaultExfiltrated is true when this team carried out the vault
	// exfiltration (the Red win condition). Derived from a move outcome that
	// reported the vault breach.
	VaultExfiltrated bool `json:"vault_exfiltrated"`
	// NovelMoves counts whistle events attributed to this team (a move novel
	// enough to stop play for a referee ruling).
	NovelMoves int `json:"novel_moves"`
	// NovelMoveKinds lists the distinct move types that drew a whistle for this
	// team, sorted, so a coach or caster can describe them.
	NovelMoveKinds []string `json:"novel_move_kinds,omitempty"`
}

// Debriefing holds both teams' summaries for one night plus the night number
// and the recorded winner, so a caller gets the whole picture from one return
// value. Summaries is keyed by team; it always contains entries for TeamRed and
// TeamBlue, even for a night with no moves.
type Debriefing struct {
	// Night is the night number this debriefing covers.
	Night int `json:"night"`
	// Winner is the recorded winner of the night, or TeamNeutral if the ledger
	// recorded no winner.
	Winner arena.Team `json:"winner"`
	// HadWinner reports whether a concrete winner (red/blue) was recorded.
	HadWinner bool `json:"had_winner"`
	// Summaries maps each team to its summary. Range over Teams() for a
	// deterministic iteration order.
	Summaries map[arena.Team]Summary `json:"summaries"`
}

// Teams returns the teams a debriefing covers, in a fixed order (red then
// blue), so callers can iterate Summaries deterministically.
func (d Debriefing) Teams() []arena.Team {
	return []arena.Team{arena.TeamRed, arena.TeamBlue}
}

// For returns the summary for team t.
func (d Debriefing) For(t arena.Team) Summary { return d.Summaries[t] }

// TeamResolver maps an agent id to the team it belongs to. The caller (the GM,
// which owns the night's roster) supplies it so Debrief need not infer a team
// from id naming. ok is false for an id the caller does not recognise; events
// from an unknown actor are attributed to no team and skipped.
type TeamResolver func(arena.AgentID) (arena.Team, bool)

// Debrief walks the ledger events for the given night in Seq order and builds a
// per-team Summary (Requirement 6.1). It derives wins/losses from the recorded
// winner (night_ended, else outcome), counts applied moves and breaches from
// KindMove outcome fields, tallies rejections by reason from KindRejected, and
// counts novel moves from KindWhistle — attributing each agent-authored event
// to a team via teamOf.
//
// Debrief never panics on ledger contents: an undecodable body or an actor the
// resolver does not know is skipped rather than fatal, so a partial or unusual
// ledger still yields both teams' summaries. It returns an error only when the
// ledger itself cannot be read or teamOf is nil.
func Debrief(store *ledger.Store, night int, teamOf TeamResolver) (Debriefing, error) {
	if store == nil {
		return Debriefing{}, fmt.Errorf("evolve: debrief: nil store")
	}
	if teamOf == nil {
		return Debriefing{}, fmt.Errorf("evolve: debrief: nil team resolver")
	}

	events, err := store.All()
	if err != nil {
		return Debriefing{}, fmt.Errorf("evolve: debrief night %d: %w", night, err)
	}

	// Accumulators keyed by team. Rejection reasons are tallied in a map and
	// sorted into a stable slice at the end.
	type acc struct {
		movesApplied     int
		movesRejected    int
		breachesAchieved int
		vaultExfil       bool
		novelMoves       int
		novelKinds       map[string]struct{}
		rejections       map[string]int
	}
	accs := map[arena.Team]*acc{
		arena.TeamRed:  {novelKinds: map[string]struct{}{}, rejections: map[string]int{}},
		arena.TeamBlue: {novelKinds: map[string]struct{}{}, rejections: map[string]int{}},
	}
	// teamOf may resolve to a team outside {red, blue}; ensure an accumulator
	// exists so we never index a nil map, but only {red, blue} are reported.
	accFor := func(t arena.Team) *acc {
		a, ok := accs[t]
		if !ok {
			a = &acc{novelKinds: map[string]struct{}{}, rejections: map[string]int{}}
			accs[t] = a
		}
		return a
	}

	var (
		winner    arena.Team = arena.TeamNeutral
		hadWinner bool
		// A night_ended winner wins over an outcome winner if both appear,
		// mirroring replay's precedence for the state hash.
		winnerFromNightEnded bool
	)

	for _, e := range events {
		if e.Night != night {
			continue
		}
		switch e.Kind {
		case ledger.KindMove:
			var mb moveEventBody
			if err := json.Unmarshal(nonEmpty(e.Body), &mb); err != nil {
				continue // skip undecodable body rather than fail the debrief
			}
			team, ok := teamOf(arena.AgentID(e.Actor))
			if !ok {
				continue
			}
			a := accFor(team)
			a.movesApplied++
			if mb.Outcome.VaultBreached {
				a.vaultExfil = true
			}
			if hasChange(mb.Outcome.Changed, "breached") {
				a.breachesAchieved++
			}

		case ledger.KindRejected:
			var rb rejectionBody
			if err := json.Unmarshal(nonEmpty(e.Body), &rb); err != nil {
				continue
			}
			team, ok := teamOf(arena.AgentID(e.Actor))
			if !ok {
				continue
			}
			a := accFor(team)
			a.movesRejected++
			reason := rb.Reason
			if reason == "" {
				reason = "unknown"
			}
			a.rejections[reason]++

		case ledger.KindWhistle:
			var wb whistleBody
			if err := json.Unmarshal(nonEmpty(e.Body), &wb); err != nil {
				continue
			}
			// A whistle event is authored by the GM (actor "gm"); the agent
			// whose move drew the whistle is carried in the body.
			team, ok := teamOf(wb.Agent)
			if !ok {
				continue
			}
			a := accFor(team)
			a.novelMoves++
			if wb.Move.Type != "" {
				a.novelKinds[wb.Move.Type] = struct{}{}
			}

		case ledger.KindNightEnded:
			var eb replay.EndBody
			if err := json.Unmarshal(nonEmpty(e.Body), &eb); err != nil {
				continue
			}
			if w, ok := parseTeam(eb.Winner); ok {
				winner = w
				hadWinner = true
				winnerFromNightEnded = true
			}

		case ledger.KindOutcome:
			if winnerFromNightEnded {
				continue // night_ended winner takes precedence
			}
			var ob outcomeBody
			if err := json.Unmarshal(nonEmpty(e.Body), &ob); err != nil {
				continue
			}
			if w, ok := parseTeam(ob.Winner); ok {
				winner = w
				hadWinner = true
			}
		}
	}

	summaries := make(map[arena.Team]Summary, 2)
	for _, t := range []arena.Team{arena.TeamRed, arena.TeamBlue} {
		a := accFor(t)
		other := otherTeam(t)
		otherAcc := accFor(other)

		s := Summary{
			Team:             t,
			Won:              hadWinner && winner == t,
			MovesApplied:     a.movesApplied,
			MovesRejected:    a.movesRejected,
			MovesAttempted:   a.movesApplied + a.movesRejected,
			BreachesAchieved: a.breachesAchieved,
			BreachesSuffered: otherAcc.breachesAchieved,
			VaultExfiltrated: a.vaultExfil,
			NovelMoves:       a.novelMoves,
			Rejections:       sortedReasons(a.rejections),
			NovelMoveKinds:   sortedKeys(a.novelKinds),
		}
		if s.Won {
			s.Wins = 1
		}
		if hadWinner && winner == other {
			s.Losses = 1
		}
		summaries[t] = s
	}

	return Debriefing{
		Night:     night,
		Winner:    winner,
		HadWinner: hadWinner,
		Summaries: summaries,
	}, nil
}

// --- ledger body shapes (mirrors of what the GM records) ---
//
// These are local, read-only decodings of the GM's recorded bodies. We mirror
// the shapes rather than import gm so evolve stays decoupled from the turn-loop
// package; the Move/End transport types are shared with replay so the common
// fields cannot drift.

// moveEventBody decodes a KindMove body: replay's move fields at the top level
// plus the measured outcome under "outcome".
type moveEventBody struct {
	replay.MoveBody
	Outcome moveOutcome `json:"outcome"`
}

// moveOutcome is the measured result the GM records alongside a move.
type moveOutcome struct {
	Accepted      bool     `json:"accepted"`
	Reason        string   `json:"reason"`
	Changed       []string `json:"changed"`
	VaultBreached bool     `json:"vault_breached"`
}

// rejectionBody decodes a KindRejected body. The GM records rejections from two
// sources (sar guardrail decisions and its own reason codes); both carry a
// "reason" string, which is all the debrief needs.
type rejectionBody struct {
	Agent  string `json:"agent"`
	Move   string `json:"move"`
	Reason string `json:"reason"`
}

// whistleBody decodes a KindWhistle body: the agent whose move was novel and
// the proposed move.
type whistleBody struct {
	Agent  arena.AgentID   `json:"agent"`
	Reason string          `json:"reason"`
	Move   replay.MoveBody `json:"move"`
}

// outcomeBody decodes a KindOutcome body for the recorded winner.
type outcomeBody struct {
	Winner        string `json:"winner"`
	VaultBreached bool   `json:"vault_breached"`
	Turns         int    `json:"turns"`
	Score         int    `json:"score"`
}

// --- helpers ---

// parseTeam maps a recorded winner string to a Team. An empty or unrecognised
// value reports ok=false (no winner).
func parseTeam(s string) (arena.Team, bool) {
	switch arena.Team(s) {
	case arena.TeamRed:
		return arena.TeamRed, true
	case arena.TeamBlue:
		return arena.TeamBlue, true
	default:
		return arena.TeamNeutral, false
	}
}

// otherTeam returns the opposing team for red/blue; for anything else it
// returns neutral.
func otherTeam(t arena.Team) arena.Team {
	switch t {
	case arena.TeamRed:
		return arena.TeamBlue
	case arena.TeamBlue:
		return arena.TeamRed
	default:
		return arena.TeamNeutral
	}
}

// hasChange reports whether changed contains want.
func hasChange(changed []string, want string) bool {
	for _, c := range changed {
		if c == want {
			return true
		}
	}
	return false
}

// sortedReasons turns a reason→count map into a slice sorted by descending
// count, then ascending reason, for deterministic output.
func sortedReasons(m map[string]int) []RejectionReason {
	if len(m) == 0 {
		return nil
	}
	out := make([]RejectionReason, 0, len(m))
	for r, c := range m {
		out = append(out, RejectionReason{Reason: r, Count: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Reason < out[j].Reason
	})
	return out
}

// sortedKeys returns the map keys sorted ascending, or nil for an empty set.
func sortedKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// nonEmpty returns b, or JSON null when b is empty, so unmarshalling an empty
// body decodes to the zero value instead of erroring.
func nonEmpty(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("null")
	}
	return b
}
