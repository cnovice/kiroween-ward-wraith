// Package commentary turns a night's ledger events into spoken lines: a horror
// narrator that speaks at the turning points of a night (dusk, dawn, a playbook
// promotion) and a sports caster that calls the live action (a room breached, a
// trap sprung, the vault reached, a run of rejected moves). It is the voice of
// Ward & Wraith — the layer that lets a non-expert follow the game (Requirement
// 9).
//
// # Themed and real travel together (Req 9.3, steering)
//
// Every line this package produces is a CommentaryLine carrying BOTH a Themed
// string (the horror/broadcast voice the audience hears) AND a Real string (the
// plain security meaning the themed line stands for, viewable on demand). The
// pairing is structural: a line cannot exist without its Real explanation,
// because the Real text is sourced from the structured data — the night theme's
// real_meaning and the manor vulnerability catalog's RealMeaning — not from any
// model. That keeps the security explanation always accurate even when the
// Themed text is enriched by an LLM.
//
// # Templated fallback and optional enrichment (design)
//
// The whole game must run offline with no credentials (Req 10.1), so both the
// narrator and the caster produce lines from deterministic templates by default:
// the same events always yield the same lines, with no wall clock and no LLM.
// An optional llm.Provider may be supplied to enrich ONLY the Themed text
// (making the horror voice richer); if the provider is nil, errors, or times
// out, the templated Themed text stands. The Real explanation is never taken
// from the LLM — it comes from the catalog/theme data — so it is always correct.
//
// # Queue-and-resume on the whistle (refined Req 9.4)
//
// When the referee's whistle is down (a pause, or a pending ruling) commentary
// must not be lost. The Pipeline here holds every line produced while paused in
// an ordered queue and emits NONE of them; when the whistle lifts it drains the
// queue in order, delivering ALL held lines before resuming live commentary.
// This is deliberately different from the web Hub's behaviour: the Hub COALESCES
// world-state frames to the single latest one (intermediate frames the frozen
// view never showed carry no value), whereas commentary PRESERVES every line in
// order (each line is a distinct utterance the audience is owed). Nothing is
// discarded and order is preserved.
//
// # Dependency rules
//
// commentary reads the recorded night; it may import arena, ledger, llm, manor,
// night and replay (the shared transport types). It decodes ledger bodies
// directly (as evolve/debrief does) rather than importing gm, and it must not
// import web. Line generation is a pure function of its inputs, so the templated
// path is fully deterministic.
package commentary

import (
	"context"
	"fmt"
	"strings"

	"ward-and-wraith/internal/llm"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/night"
)

// Role identifies which voice spoke a line. The narrator speaks at a night's
// turning points in a horror tone (Req 9.1); the caster calls the live action
// (Req 9.2).
type Role string

const (
	// RoleNarrator is the horror narrator, heard at dusk, dawn and on a
	// playbook promotion.
	RoleNarrator Role = "narrator"
	// RoleCaster is the live sports caster, heard on significant in-night
	// events.
	RoleCaster Role = "caster"
)

// Trigger names the kind of moment that produced a line, so a UI or test can
// group or filter commentary without re-deriving it from the ledger.
type Trigger string

const (
	// TriggerNightStarted fires when a night begins (narrator, Req 9.1).
	TriggerNightStarted Trigger = "night_started"
	// TriggerNightEnded fires when a night ends (narrator, Req 9.1).
	TriggerNightEnded Trigger = "night_ended"
	// TriggerPromoted fires when a playbook is promoted (narrator, design).
	TriggerPromoted Trigger = "promoted"
	// TriggerBreach fires when a room is breached (caster, Req 9.2).
	TriggerBreach Trigger = "breach"
	// TriggerTrapSprung fires when a Blue trap is set/sprung (caster, Req 9.2).
	TriggerTrapSprung Trigger = "trap_sprung"
	// TriggerVaultReached fires when Red exfiltrates the vault (caster, Req 9.2).
	TriggerVaultReached Trigger = "vault_reached"
	// TriggerRejectionStreak fires when a team strings together rejected moves
	// (caster, Req 9.2).
	TriggerRejectionStreak Trigger = "rejection_streak"
)

// CommentaryLine is a single spoken line. Themed and Real always travel
// together (Req 9.3): Themed is the audience-facing voice, Real is the security
// explanation viewable on demand. Role says who spoke it and Trigger/Night/Turn
// place it on the night's timeline. A well-formed line has non-empty Themed and
// Real.
type CommentaryLine struct {
	// Role is the voice that produced the line (narrator or caster).
	Role Role `json:"role"`
	// Trigger is the moment that produced the line.
	Trigger Trigger `json:"trigger"`
	// Night is the night number the line belongs to.
	Night int `json:"night"`
	// Turn is the turn the line was produced at (0 for dusk/dawn lines).
	Turn int `json:"turn"`
	// Themed is the horror/broadcast voice the audience hears. Never empty for
	// a produced line; may be LLM-enriched when a provider is supplied.
	Themed string `json:"themed"`
	// Real is the plain security meaning the themed line stands for, viewable
	// on demand (Req 9.3). Sourced from the theme/manor catalog, never the LLM,
	// so it is always accurate. Never empty for a produced line.
	Real string `json:"real"`
}

// Commentator produces CommentaryLines from night events. It holds the night
// theme catalog (for the narrator's dusk/dawn lines and real meanings), an
// index of the manor vulnerability catalog (to pair a breached room with its
// real security flaw), and an optional llm.Provider that enriches Themed text
// only. The zero value is not usable; build one with New.
//
// A Commentator is a pure projection: its narrator and caster methods produce
// lines deterministically from their inputs. It does not itself handle the
// whistle queue — that is the Pipeline's job — so the same Commentator can be
// used with or without a Pipeline.
type Commentator struct {
	themes *night.Catalog
	// byNode / byClass index the manor catalog so a breach on a node or a
	// move of a given class can be paired with the real security meaning.
	// They are read by keyed lookup only; nothing ranges over them to produce
	// output, so map-iteration order never affects a produced line.
	byNode  map[string]manor.Vuln
	byClass map[string]manor.Vuln
	// provider optionally enriches Themed text. Nil means templated-only.
	provider llm.Provider
	// enrichBudget caps tokens for an enrichment call; ignored when provider
	// is nil.
	enrichBudget int
}

// Option configures a Commentator at construction.
type Option func(*Commentator)

// WithProvider supplies an llm.Provider that enriches the Themed text of
// produced lines. The Real explanation is never taken from the provider, so
// enrichment can only change the horror voice, never the security meaning. A
// nil provider (the default) yields templated Themed text.
func WithProvider(p llm.Provider) Option {
	return func(c *Commentator) { c.provider = p }
}

// WithEnrichBudget sets the per-call token cap for Themed enrichment. Ignored
// when no provider is configured. A non-positive value uses a small default.
func WithEnrichBudget(tokens int) Option {
	return func(c *Commentator) { c.enrichBudget = tokens }
}

// defaultEnrichBudget bounds a Themed-enrichment completion. Commentary lines
// are short, so a small cap is plenty and keeps any real provider cheap.
const defaultEnrichBudget = 120

// New builds a Commentator over the night theme catalog and the static manor
// vulnerability catalog. themes may be nil (the narrator then falls back to a
// generic dusk/dawn line that still carries a real explanation), which keeps
// commentary usable in tests that do not load the themes.
func New(themes *night.Catalog, opts ...Option) *Commentator {
	c := &Commentator{
		themes:       themes,
		byNode:       map[string]manor.Vuln{},
		byClass:      map[string]manor.Vuln{},
		enrichBudget: defaultEnrichBudget,
	}
	for _, v := range manor.Catalog() {
		c.byNode[string(v.Node)] = v
		// First class wins; the catalog has one vuln per class in practice.
		if _, ok := c.byClass[v.Class]; !ok {
			c.byClass[v.Class] = v
		}
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// NarrateNightStarted produces the horror narrator's dusk line for night n (Req
// 9.1). It uses the night theme's themed_intro as the Themed voice and the
// theme's real_meaning as the Real explanation; when no theme is available it
// falls back to a generic-but-horror templated line that still pairs a real
// security meaning. The result is a single line with both fields non-empty.
func (c *Commentator) NarrateNightStarted(ctx context.Context, n int) CommentaryLine {
	themed, real := c.themeTexts(n)
	if themed == "" {
		themed = fmt.Sprintf("Night %d falls over Localhost Manor. The wraiths stir beyond the porch, and the house holds its breath.", n)
	}
	if real == "" {
		real = fmt.Sprintf("Night %d begins: a fresh red-team exercise against the manor's known weaknesses.", n)
	}
	line := CommentaryLine{
		Role:    RoleNarrator,
		Trigger: TriggerNightStarted,
		Night:   n,
		Turn:    0,
		Themed:  themed,
		Real:    real,
	}
	return c.enrich(ctx, line)
}

// NarrateNightEnded produces the horror narrator's dawn line for night n (Req
// 9.1), coloured by who prevailed. winner is the recorded winner string
// ("red", "blue", or empty for no winner). The Real explanation states the
// security outcome plainly.
func (c *Commentator) NarrateNightEnded(ctx context.Context, n int, winner string) CommentaryLine {
	var themed, real string
	switch winner {
	case "red":
		themed = fmt.Sprintf("Dawn breaks on night %d, but too late — the wraiths reached the vault and slipped back into the dark with the manor's secrets.", n)
		real = fmt.Sprintf("Night %d ended with a red-team win: the attackers reached and exfiltrated the customer-data store.", n)
	case "blue":
		themed = fmt.Sprintf("Dawn breaks on night %d and the hunters still hold the house. The wraiths retreat empty-handed into the morning mist.", n)
		real = fmt.Sprintf("Night %d ended with a blue-team win: the defenders held the vault; no data was exfiltrated.", n)
	default:
		themed = fmt.Sprintf("Dawn breaks on night %d. The manor stands, uneasy, as the wraiths fade with the light.", n)
		real = fmt.Sprintf("Night %d ended with no decisive winner recorded.", n)
	}
	line := CommentaryLine{
		Role:    RoleNarrator,
		Trigger: TriggerNightEnded,
		Night:   n,
		Turn:    0,
		Themed:  themed,
		Real:    real,
	}
	return c.enrich(ctx, line)
}

// NarratePromoted produces the horror narrator's line when a team's playbook is
// promoted (design: narrator triggers include Promoted). team is "red" or
// "blue"; toVersion is the new playbook version. The Real explanation says what
// promotion means in security terms.
func (c *Commentator) NarratePromoted(ctx context.Context, n int, team string, toVersion int) CommentaryLine {
	var themed string
	switch team {
	case "red":
		themed = fmt.Sprintf("The wraiths have learned. By night %d their grimoire is rewritten — a new edition of malice, version %d, carried into the dark.", n, toVersion)
	case "blue":
		themed = fmt.Sprintf("The hunters have learned. By night %d the house's wards are redrawn — a new vigil, version %d, set against the coming nights.", n, toVersion)
	default:
		themed = fmt.Sprintf("A playbook is rewritten on night %d: version %d takes the field.", n, toVersion)
	}
	real := fmt.Sprintf("The %s team's playbook was promoted to version %d after beating prior versions at the hall-of-fame gate.", teamLabel(team), toVersion)
	line := CommentaryLine{
		Role:    RoleNarrator,
		Trigger: TriggerPromoted,
		Night:   n,
		Turn:    0,
		Themed:  themed,
		Real:    real,
	}
	return c.enrich(ctx, line)
}

// themeTexts returns the themed_intro and real_meaning for night n from the
// catalog, or empty strings when no catalog or no such night.
func (c *Commentator) themeTexts(n int) (themed, real string) {
	if c.themes == nil {
		return "", ""
	}
	t, ok := c.themes.Theme(n)
	if !ok {
		return "", ""
	}
	return t.ThemedIntro, t.RealMeaning
}

// teamLabel maps a team code to a readable label for the Real explanation.
func teamLabel(team string) string {
	switch team {
	case "red":
		return "red (attacking)"
	case "blue":
		return "blue (defending)"
	default:
		return team
	}
}

// enrich optionally rewrites a line's Themed text using the provider. The Real
// field is never touched. Any failure (nil provider, error, timeout, or empty
// output) leaves the templated Themed text in place, so the fallback is always
// safe. Determinism of the templated path is preserved: with no provider this
// is the identity function.
func (c *Commentator) enrich(ctx context.Context, line CommentaryLine) CommentaryLine {
	if c.provider == nil {
		return line
	}
	budget := c.enrichBudget
	if budget <= 0 {
		budget = defaultEnrichBudget
	}
	req := llm.Request{
		System:    "You are a horror narrator and sports caster for a security wargame. Rewrite the line in one vivid sentence. Keep the same meaning. Do not add facts.",
		Prompt:    fmt.Sprintf("role=%s trigger=%s night=%d line=%q", line.Role, line.Trigger, line.Night, line.Themed),
		MaxTokens: budget,
		// Seed derived from the line so the same line enriches reproducibly for
		// a deterministic provider (the mock); real providers ignore Seed.
		Seed: enrichSeed(line),
	}
	resp, err := c.provider.Complete(ctx, req)
	if err != nil {
		return line // templated Themed text stands (fallback).
	}
	if text := strings.TrimSpace(resp.Text); text != "" {
		line.Themed = text
	}
	return line
}

// enrichSeed derives a stable seed from a line so a deterministic provider
// enriches the same line identically across runs. It is an FNV-1a fold over the
// line's identifying text; the sign is cleared so the seed is non-negative.
func enrichSeed(line CommentaryLine) int64 {
	var h uint64 = 1469598103934665603 // FNV-1a offset basis
	for _, b := range []byte(string(line.Role) + "|" + string(line.Trigger) + "|" + line.Themed) {
		h ^= uint64(b)
		h *= 1099511628211
	}
	return int64(h & 0x7fffffffffffffff)
}
