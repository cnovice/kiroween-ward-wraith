// coach.go is the rewrite half of the morning loop: it turns a night's debrief
// into a brand-new candidate playbook version for one team (Requirement 6.2)
// and writes it to disk as an immutable file (Requirement 6.4).
//
// A Coach is a thin, deterministic wrapper around an llm.Provider. Given a
// team's current playbook body and that team's Summary from the night just
// ended, it builds a themed "rewrite your strategy for the next night" prompt,
// asks the provider for the new body, and assembles a Candidate: the same
// shape a crew.Playbook has, with Version bumped to N+1 and Parent pointing at
// vN. With the mock provider the whole thing is reproducible (same current
// body + same summary + same seed => identical candidate), so the morning loop
// replays offline bit-for-bit.
//
// # Immutability (Req 6.4)
//
// Playbook versions never change once written. WriteCandidate enforces this at
// the filesystem level: it opens the target vN+1.md with O_CREATE|O_EXCL, so if
// the file already exists the open fails and the existing version is left
// untouched. The immutability guarantee therefore does not rely on a
// check-then-write race; the kernel refuses the overwrite. Recording the
// promotion of a candidate in the ledger is a separate concern (task 11.3).
//
// # Dependency rules
//
// evolve may import arena, crew and llm (crew does not import evolve, so there
// is no cycle). It must not import web. The coach reads no wall clock: the
// created-night stamp is a caller-supplied int, and the provider output is a
// pure function of the request for the mock, so a written candidate is a pure
// function of its inputs.
package evolve

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/crew"
	"ward-and-wraith/internal/llm"
)

// coachMaxTokens is the per-call token budget the coach asks the provider for
// when rewriting a playbook. It is generous enough for a full strategy document
// but bounded so a real provider call cannot run away (Req 10: every external
// call has a token budget). The mock ignores the absolute size beyond clamping
// its reported usage.
const coachMaxTokens = 2000

// Candidate is a proposed new playbook version produced by a Coach. It mirrors
// crew.Playbook's fields so it can be serialized to the same on-disk format and
// read back by crew.ParsePlaybook. A Candidate is only a proposal: it becomes a
// real, immutable version when WriteCandidate persists it, and it is promoted
// (recorded in the ledger) separately by the gate (task 11.3).
type Candidate struct {
	// Team is the side this candidate belongs to (red or blue).
	Team arena.Team
	// Version is the new version number, one greater than the parent playbook's
	// version.
	Version int
	// Parent names the version this candidate was rewritten from, formatted as
	// "v{N}" (e.g. "v1"). A candidate always has a parent — only the hand-authored
	// v1 playbooks have none.
	Parent string
	// CreatedNight is the night that was just debriefed, i.e. the night whose
	// autopsy produced this rewrite. It is a passed-in integer, never time.Now,
	// so candidates are reproducible.
	CreatedNight int
	// Body is the rewritten strategy text — the coach's (or, with the mock, the
	// deterministic stand-in's) output. Never empty for a candidate a Coach
	// returns.
	Body string
}

// Coach rewrites one team's playbook each morning by asking an llm.Provider to
// turn a night's debrief into a fresh strategy (Req 6.2). It holds only the
// provider and a seed; all per-night material is passed to Propose, so one
// Coach can rewrite for either team across many nights deterministically.
type Coach struct {
	// provider is the LLM backing the rewrite. In tests this is llm.NewMock(),
	// which makes Propose a pure function of its inputs.
	provider llm.Provider
	// seed makes the rewrite reproducible with a deterministic provider: the
	// same seed, current body and summary yield the same candidate body.
	seed int64
}

// NewCoach builds a Coach over a provider and a seed. The seed is forwarded to
// the provider on every completion so the mock provider's output is a stable
// function of (seed, prompt); a real provider ignores it. A nil provider is
// rejected at Propose time rather than here so a zero Coach is still a value.
func NewCoach(provider llm.Provider, seed int64) *Coach {
	return &Coach{provider: provider, seed: seed}
}

// Propose produces the next candidate playbook version for team from its
// current playbook and that team's Summary for the night just ended
// (Requirement 6.2). It builds a themed rewrite prompt from the current body
// and the debrief, calls the provider once, and assembles a Candidate with
// Version = current.Version+1, Parent = "v{current.Version}", CreatedNight =
// night, and Body = the provider's output.
//
// current is the parent playbook (typically read from disk with
// crew.ParsePlaybook). Its Version must be >= 1; the candidate is that + 1.
//
// # Timeout handling
//
// The coach honors ctx. If the provider reports a timeout (llm.ErrTimeout —
// what the mock returns for an already-expired or cancelled context), Propose
// does NOT invent strategy and does NOT silently succeed: it carries the parent
// body forward unchanged into the candidate and returns that candidate together
// with a wrapped llm.ErrTimeout error. This makes the degraded case explicit
// and safe for the caller:
//
//   - a caller that wants to fail the morning rewrite can check the error (with
//     errors.Is(err, llm.ErrTimeout)) and discard the candidate;
//   - a caller that prefers resilience can ignore the error and still write a
//     valid candidate (the previous night's proven strategy, re-stamped for the
//     new version) rather than crashing.
//
// Either way the returned Candidate is well-formed and never has an empty body,
// so WriteCandidate can persist it. Any other provider error is returned with a
// zero Candidate (nothing usable to carry forward beyond the body, and the
// failure is not a routine timeout).
func (c *Coach) Propose(ctx context.Context, team arena.Team, current crew.Playbook, summary Summary, night int) (Candidate, error) {
	if c == nil || c.provider == nil {
		return Candidate{}, fmt.Errorf("evolve: coach: nil provider")
	}
	if current.Version < 1 {
		return Candidate{}, fmt.Errorf("evolve: coach: parent playbook version must be >= 1, got %d", current.Version)
	}

	parent := fmt.Sprintf("v%d", current.Version)
	nextVersion := current.Version + 1

	system := coachSystemPrompt(team)
	prompt := coachPrompt(team, current, summary, night, nextVersion)

	resp, err := c.provider.Complete(ctx, llm.Request{
		System:    system,
		Prompt:    prompt,
		MaxTokens: coachMaxTokens,
		Seed:      c.seed,
	})
	if err != nil {
		// A routine timeout degrades gracefully: carry the parent's proven body
		// forward so the morning loop still yields a valid, immutable candidate.
		// The error is surfaced so the caller can decide to accept or discard.
		if errors.Is(err, llm.ErrTimeout) {
			return Candidate{
				Team:         team,
				Version:      nextVersion,
				Parent:       parent,
				CreatedNight: night,
				Body:         carriedForwardBody(current, night),
			}, fmt.Errorf("evolve: coach rewrite for %s v%d timed out, carrying v%d forward: %w", team, nextVersion, current.Version, err)
		}
		return Candidate{}, fmt.Errorf("evolve: coach rewrite for %s v%d: %w", team, nextVersion, err)
	}

	body := strings.TrimSpace(resp.Text)
	if body == "" {
		// A provider that returns nothing is treated like a timeout: never emit
		// an empty-bodied candidate (crew.ParsePlaybook would reject it).
		body = carriedForwardBody(current, night)
	}

	return Candidate{
		Team:         team,
		Version:      nextVersion,
		Parent:       parent,
		CreatedNight: night,
		Body:         body,
	}, nil
}

// carriedForwardBody returns a body to use when the coach could not produce a
// fresh rewrite: the parent's body, prefixed with a short note so the resulting
// version is still a valid, non-empty playbook and a reader can see it was
// carried forward rather than freshly written. Deterministic (no wall clock).
func carriedForwardBody(current crew.Playbook, night int) string {
	note := fmt.Sprintf("> _Coach fell silent on night %d; the crew carries forward the previous night's strategy unchanged._\n\n", night)
	return note + strings.TrimSpace(current.Body)
}

// coachSystemPrompt is the persona the coach speaks in: a themed strategist for
// one team, instructed to produce a markdown strategy body only (no front
// matter — WriteCandidate owns that). It is a pure function of the team.
func coachSystemPrompt(team arena.Team) string {
	switch team {
	case arena.TeamRed:
		return "You are the Red coach of Localhost Manor: strategist for the wraiths who raid the house each night. " +
			"After every night's autopsy you rewrite the crew's playbook for the next raid. " +
			"Speak in the manor's horror voice, but every instruction must map to a real tactic. " +
			"Learn from what got your wraiths rejected, where they lost time, and what the hunters defended. " +
			"Respond with the markdown strategy body only — no front matter, no fences."
	case arena.TeamBlue:
		return "You are the Blue coach of Localhost Manor: strategist for the hunters who ward the house each night. " +
			"After every night's autopsy you rewrite the crew's playbook for the next watch. " +
			"Speak in the manor's horror voice, but every instruction must map to a real defense. " +
			"Learn from where the wraiths breached, what your traps caught, and which rooms you never guarded. " +
			"Respond with the markdown strategy body only — no front matter, no fences."
	default:
		return "You are a coach of Localhost Manor rewriting a team's strategy after a night's autopsy. " +
			"Respond with the markdown strategy body only — no front matter, no fences."
	}
}

// coachPrompt assembles the rewrite request: the current strategy to improve on
// plus a readable digest of the night's debrief (what the team attempted,
// achieved, got rejected for, and any novel moves), and an instruction to
// produce the next version. It is a pure, deterministic function of its inputs
// — rejection reasons and novel-move kinds already arrive sorted from the
// Summary, so the text is byte-stable.
func coachPrompt(team arena.Team, current crew.Playbook, summary Summary, night, nextVersion int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Rewrite the %s playbook as version %d, for the night after night %d.\n\n", team, nextVersion, night)

	b.WriteString("## Current strategy (version ")
	fmt.Fprintf(&b, "%d)\n\n", current.Version)
	b.WriteString(strings.TrimSpace(current.Body))
	b.WriteString("\n\n")

	b.WriteString("## What happened on night ")
	fmt.Fprintf(&b, "%d\n\n", night)
	if summary.Won {
		b.WriteString("- Outcome: your team WON the night.\n")
	} else {
		b.WriteString("- Outcome: your team did not win the night.\n")
	}
	fmt.Fprintf(&b, "- Moves attempted: %d (applied %d, rejected %d).\n",
		summary.MovesAttempted, summary.MovesApplied, summary.MovesRejected)
	fmt.Fprintf(&b, "- Breaches achieved: %d; breaches suffered: %d.\n",
		summary.BreachesAchieved, summary.BreachesSuffered)
	if summary.VaultExfiltrated {
		b.WriteString("- The vault was exfiltrated by your team.\n")
	}
	if len(summary.Rejections) > 0 {
		b.WriteString("- Moves were rejected for these reasons (most frequent first):\n")
		for _, r := range summary.Rejections {
			fmt.Fprintf(&b, "  - %s (x%d)\n", r.Reason, r.Count)
		}
	} else {
		b.WriteString("- No moves were rejected.\n")
	}
	if summary.NovelMoves > 0 {
		fmt.Fprintf(&b, "- %d novel move(s) drew a referee whistle", summary.NovelMoves)
		if len(summary.NovelMoveKinds) > 0 {
			fmt.Fprintf(&b, " (kinds: %s)", strings.Join(summary.NovelMoveKinds, ", "))
		}
		b.WriteString(".\n")
	}

	b.WriteString("\n## Your task\n\n")
	b.WriteString("Rewrite the strategy for the next night. Cut what wasted time, double down on what worked, ")
	b.WriteString("and answer the mistakes above. Respond with the markdown strategy body only.\n")

	return b.String()
}

// WriteCandidate persists a Candidate as an immutable playbook file under
// baseDir, at baseDir/<team>/v<Version>.md, and returns the path written
// (Requirement 6.4). It creates the team subdirectory if needed, then opens the
// target with os.O_CREATE|os.O_EXCL|os.O_WRONLY: if a file for that version
// already exists the open fails with a wrapped os.ErrExist and the existing
// file is left byte-for-byte unchanged. Immutability is thus enforced by the
// filesystem, not by a check-then-write that could race.
//
// baseDir is explicit so production uses the repo's "playbooks" directory while
// tests write to a temp dir. The written file round-trips through
// crew.ParsePlaybook: it uses the same `---` front-matter fence and the keys
// team, version, parent, created_night.
func WriteCandidate(baseDir string, pb Candidate) (path string, err error) {
	if pb.Team != arena.TeamRed && pb.Team != arena.TeamBlue {
		return "", fmt.Errorf("evolve: write candidate: invalid team %q", pb.Team)
	}
	if pb.Version < 1 {
		return "", fmt.Errorf("evolve: write candidate: invalid version %d for %s", pb.Version, pb.Team)
	}
	if strings.TrimSpace(pb.Body) == "" {
		return "", fmt.Errorf("evolve: write candidate: empty body for %s v%d", pb.Team, pb.Version)
	}

	dir := filepath.Join(baseDir, string(pb.Team))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("evolve: write candidate: mkdir %q: %w", dir, err)
	}
	path = filepath.Join(dir, fmt.Sprintf("v%d.md", pb.Version))

	// O_EXCL makes the kernel refuse to create the file if it already exists:
	// this is the immutability guard (Req 6.4). An existing version is never
	// overwritten or truncated.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("evolve: write candidate: version already exists and is immutable at %q: %w", path, err)
		}
		return "", fmt.Errorf("evolve: write candidate: open %q: %w", path, err)
	}
	defer func() {
		// Report a close error only if the write itself succeeded.
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("evolve: write candidate: close %q: %w", path, cerr)
		}
	}()

	if _, werr := f.WriteString(renderCandidate(pb)); werr != nil {
		return "", fmt.Errorf("evolve: write candidate: write %q: %w", path, werr)
	}
	return path, nil
}

// renderCandidate serializes a Candidate to the on-disk playbook format:
// a `---`-fenced front-matter block (team, version, parent, created_night) in
// the exact keys crew.ParsePlaybook reads, followed by the markdown body. The
// parent is written as-is (already "v{N}"); an empty parent is normalized to
// "none" so the file still carries all four required keys.
func renderCandidate(pb Candidate) string {
	parent := pb.Parent
	if strings.TrimSpace(parent) == "" {
		parent = "none"
	}
	var b strings.Builder
	b.WriteString(frontMatterFence)
	b.WriteString("\n")
	fmt.Fprintf(&b, "team: %s\n", pb.Team)
	fmt.Fprintf(&b, "version: %d\n", pb.Version)
	fmt.Fprintf(&b, "parent: %s\n", parent)
	fmt.Fprintf(&b, "created_night: %d\n", pb.CreatedNight)
	b.WriteString(frontMatterFence)
	b.WriteString("\n\n")
	b.WriteString(strings.TrimSpace(pb.Body))
	b.WriteString("\n")
	return b.String()
}

// frontMatterFence mirrors the crew package's front-matter delimiter so written
// candidates use the identical fence crew.ParsePlaybook expects. It is defined
// here (rather than imported) because the crew constant is unexported; the two
// must stay in sync, which the round-trip test guards.
const frontMatterFence = "---"

// _ pins the crew import so the round-trip contract (WriteCandidate output is
// readable by crew.ParsePlaybook) is part of this file's compile surface.
var _ = crew.ParsePlaybook
