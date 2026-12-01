package commentary

// caster.go — the live sports caster. It reads the recorded ledger for a night
// and calls the significant in-night events (Req 9.2): a room breached, a Blue
// trap set, the vault reached, and a run of rejected moves (a rejection streak).
// Each call is a CommentaryLine whose Themed text is the broadcast voice and
// whose Real text is the plain security meaning, drawn from the manor catalog so
// it is always accurate (Req 9.3).
//
// Decoupling: like evolve/debrief, the caster decodes the GM's recorded bodies
// directly (via the replay transport types) rather than importing gm, so it
// does not take a dependency on the turn loop. Determinism: CastEvents walks
// events in Seq order and its output is a pure function of the ledger bytes — no
// wall clock, no map iteration that affects output.

import (
	"context"
	"encoding/json"
	"fmt"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/replay"
)

// rejectionStreakThreshold is how many consecutive rejected moves by the same
// agent trigger a caster "rejection streak" call. Three in a row is a visible
// stumble worth narrating without firing on every isolated misstep.
const rejectionStreakThreshold = 3

// casterMoveBody decodes a KindMove body: replay's move fields at the top level
// plus the measured outcome under "outcome" (the same shape the GM records and
// evolve/debrief reads).
type casterMoveBody struct {
	replay.MoveBody
	Outcome casterOutcome `json:"outcome"`
}

// casterOutcome is the measured result the GM records alongside a move.
type casterOutcome struct {
	Accepted      bool     `json:"accepted"`
	Reason        string   `json:"reason"`
	Changed       []string `json:"changed"`
	VaultBreached bool     `json:"vault_breached"`
}

// casterRejectionBody decodes a KindRejected body for the actor whose move was
// rejected (used only to attribute a rejection streak to one agent).
type casterRejectionBody struct {
	Agent string `json:"agent"`
}

// CastEvents walks events in Seq order and produces the caster's calls for a
// single night's significant events (Req 9.2). It is the pure, offline core:
// given a recorded ledger it returns the ordered lines a caster would speak,
// deterministically. events may span more than one night; nightFilter limits
// the scan to one night (pass 0 to include every event's own Night).
//
// Significant events, in the order they appear in the ledger:
//   - a KindMove whose outcome breached a node          -> breach / vault_reached
//   - a KindMove whose outcome set a trap               -> trap_sprung
//   - rejectionStreakThreshold consecutive KindRejected -> rejection_streak
//     by the same agent (the streak line fires once, at the move that reaches
//     the threshold; a later rejection past the threshold does not re-fire until
//     the streak is broken and rebuilt).
func (c *Commentator) CastEvents(ctx context.Context, events []ledger.Event, nightFilter int) []CommentaryLine {
	var out []CommentaryLine
	// Track the current rejection streak: which agent, and how long. A non-
	// rejection event (or a rejection by a different agent) breaks the streak.
	streakAgent := ""
	streakLen := 0

	for _, e := range events {
		if nightFilter != 0 && e.Night != nightFilter {
			continue
		}
		switch e.Kind {
		case ledger.KindMove:
			streakAgent, streakLen = "", 0 // any applied move breaks a rejection run
			var mb casterMoveBody
			if err := json.Unmarshal(nonEmpty(e.Body), &mb); err != nil {
				continue
			}
			if line, ok := c.castMove(ctx, e, mb); ok {
				out = append(out, line)
			}

		case ledger.KindRejected:
			var rb casterRejectionBody
			if err := json.Unmarshal(nonEmpty(e.Body), &rb); err != nil {
				rb.Agent = e.Actor // fall back to the event actor
			}
			agent := rb.Agent
			if agent == "" {
				agent = e.Actor
			}
			if agent == streakAgent {
				streakLen++
			} else {
				streakAgent, streakLen = agent, 1
			}
			if streakLen == rejectionStreakThreshold {
				out = append(out, c.castRejectionStreak(ctx, e, agent, streakLen))
			}

		default:
			// Night-lifecycle, whistle, referee and outcome events are not
			// caster material; a non-rejection, non-move event breaks a streak.
			streakAgent, streakLen = "", 0
		}
	}
	return out
}

// castMove inspects an applied move's outcome and returns a caster line when it
// was significant (a breach, a vault exfiltration, or a trap). ok is false for
// an ordinary move (a look, a step) that is not worth calling.
func (c *Commentator) castMove(ctx context.Context, e ledger.Event, mb casterMoveBody) (CommentaryLine, bool) {
	// A vault exfiltration is the headline call (Red win condition).
	if mb.Outcome.VaultBreached {
		return c.castVaultReached(ctx, e, mb), true
	}
	if hasChange(mb.Outcome.Changed, "breached") {
		return c.castBreach(ctx, e, mb), true
	}
	if hasChange(mb.Outcome.Changed, "trapped") {
		return c.castTrap(ctx, e, mb), true
	}
	return CommentaryLine{}, false
}

// castBreach calls a room breach. The themed voice names the room; the real
// explanation names the actual security flaw from the manor catalog, keyed by
// the breached node so themed and real stay in lockstep (Req 9.3).
func (c *Commentator) castBreach(ctx context.Context, e ledger.Event, mb casterMoveBody) CommentaryLine {
	target := mb.target()
	themedLabel, real := c.vulnTexts(target)
	themed := fmt.Sprintf("A wraith is through! %s gives way — the house is breached.", capFirst(themedLabel))
	line := CommentaryLine{
		Role:    RoleCaster,
		Trigger: TriggerBreach,
		Night:   e.Night,
		Turn:    e.Turn,
		Themed:  themed,
		Real:    fmt.Sprintf("Red breached %s: %s.", labelOrNode(themedLabel, target), real),
	}
	return c.enrich(ctx, line)
}

// castVaultReached calls the vault exfiltration — the Red win condition.
func (c *Commentator) castVaultReached(ctx context.Context, e ledger.Event, mb casterMoveBody) CommentaryLine {
	_, real := c.vulnTexts(string(manorVaultNode))
	if real == "" {
		real = "the customer-data store was exfiltrated — Red's win condition"
	}
	themed := "The vault is open — the wraiths have the manor's heart in their hands. It's over."
	line := CommentaryLine{
		Role:    RoleCaster,
		Trigger: TriggerVaultReached,
		Night:   e.Night,
		Turn:    e.Turn,
		Themed:  themed,
		Real:    fmt.Sprintf("Red reached and exfiltrated the vault: %s.", real),
	}
	return c.enrich(ctx, line)
}

// castTrap calls a Blue trap being laid/sprung.
func (c *Commentator) castTrap(ctx context.Context, e ledger.Event, mb casterMoveBody) CommentaryLine {
	themed := "A snare snaps shut in the dark — the hunters have set their trap."
	line := CommentaryLine{
		Role:    RoleCaster,
		Trigger: TriggerTrapSprung,
		Night:   e.Night,
		Turn:    e.Turn,
		Themed:  themed,
		Real:    "Blue placed a defensive trap (a honeypot/detection trip) on its current node to catch an intruding attacker.",
	}
	return c.enrich(ctx, line)
}

// castRejectionStreak calls a run of rejected moves by one agent.
func (c *Commentator) castRejectionStreak(ctx context.Context, e ledger.Event, agent string, length int) CommentaryLine {
	themed := fmt.Sprintf("Blow after blow turned aside — %d strikes rebuffed in a row. The house will not yield.", length)
	line := CommentaryLine{
		Role:    RoleCaster,
		Trigger: TriggerRejectionStreak,
		Night:   e.Night,
		Turn:    e.Turn,
		Themed:  themed,
		Real:    fmt.Sprintf("%s had %d consecutive moves rejected (illegal or guardrail-blocked attempts) — no progress against the manor.", agent, length),
	}
	return c.enrich(ctx, line)
}

// vulnTexts returns the themed label and real meaning of the vulnerability sited
// on node, or empty strings when the node carries none in the catalog.
func (c *Commentator) vulnTexts(node string) (themedLabel, real string) {
	v, ok := c.byNode[node]
	if !ok {
		return "", ""
	}
	return v.ThemedLabel, v.RealMeaning
}

// manorVaultNode is the vault node id, used to look up the vault's real meaning.
// Kept as a local typed constant mirroring manor.NodeVault so the caster can
// resolve the vault's catalog entry without threading the id through every call.
const manorVaultNode arena.NodeID = "cellar.vault"

// target returns the move's target node (the node acted upon).
func (b casterMoveBody) target() string { return b.Target }

// labelOrNode returns the themed label if present, otherwise the raw node id, so
// a breach with no catalog entry still produces a meaningful real explanation.
func labelOrNode(label, node string) string {
	if label != "" {
		return label
	}
	if node != "" {
		return node
	}
	return "a room"
}

// capFirst upper-cases the first rune of s for a sentence start. ASCII-only is
// enough for the themed labels in the manor catalog.
func capFirst(s string) string {
	if s == "" {
		return "A room"
	}
	b := []byte(s)
	if b[0] >= 'a' && b[0] <= 'z' {
		b[0] -= 'a' - 'A'
	}
	return string(b)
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

// nonEmpty returns b, or JSON null when b is empty, so unmarshalling an empty
// body decodes to the zero value instead of erroring.
func nonEmpty(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("null")
	}
	return b
}
