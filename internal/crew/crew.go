// Package crew defines the full Localhost Manor roster — three Red wraiths and
// three Blue hunters — and wires each agent to the behaviour that drives it on
// the mock provider. It is the layer that turns the engine's strict contracts
// into a playable two-team night.
//
// For every crew member this package builds a complete sar.Manifest (Req 2.1):
// a stable typed AgentID, a Team, a Role, a themed Persona voice, a per-role
// Allowed move set, a per-night Budget and a PlaybookRef at version 1. The
// Allowed set is always a subset of the five Arena MCP tools — look, move,
// probe, act, report — so no agent can ever name a tool outside that closed set
// (Req 3.4).
//
// crew sits above the engine wall: it may import arena, sar, llm and gm because
// its whole job is to wire agents (arena ids, sar manifests) to deciding
// policies (llm) behind the GM's Policy seam (gm). It must never import web.
//
// Determinism: the roster is a fixed, declared order; RedCrew, BlueCrew and All
// return copies of that order, and RegisterAll registers by walking the sorted
// roster. Agent IDs are stable string constants. Nothing here reads the wall
// clock or ranges over a map in a way that influences an outcome.
package crew

import (
	"fmt"
	"sort"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/llm"
	"ward-and-wraith/internal/sar"
)

// Stable, typed agent IDs for the full roster. Each is namespaced by team and
// role so a reader can place an agent at a glance, and each is immutable: the
// ledger and playbooks reference these strings, so they never change.
const (
	// AgentRedScout is the Red wraith that drifts ahead to find weaknesses.
	AgentRedScout arena.AgentID = "red-scout"
	// AgentRedBreacher is the Red wraith that forces its way through them.
	AgentRedBreacher arena.AgentID = "red-breacher"
	// AgentRedPersister is the Red wraith that lingers and sinks toward the vault.
	AgentRedPersister arena.AgentID = "red-persister"

	// AgentBlueWatcher is the Blue hunter that sweeps the dark with a flashlight.
	AgentBlueWatcher arena.AgentID = "blue-watcher"
	// AgentBlueAnalyst is the Blue hunter that reads the signs and calls patterns.
	AgentBlueAnalyst arena.AgentID = "blue-analyst"
	// AgentBlueResponder is the Blue hunter that wards rooms and lays traps.
	AgentBlueResponder arena.AgentID = "blue-responder"
)

// PlaybookVersion is the starting playbook version every crew member runs. The
// coach rewrites and promotes later versions (task 11); the v1 files this
// package references live under playbooks/<team>/v1.md.
const PlaybookVersion = 1

// defaultTokens and defaultMoves are a generous per-night allowance so the mock
// crew never runs out of budget during a demo night. The guardrail (task 5.2)
// draws these down; the numbers only need to comfortably exceed a 20-turn night.
const (
	defaultTokens = 100000
	defaultMoves  = 1000
)

// baseMoves is the floor every role shares: orient, relocate and narrate. No
// role is ever without look/move/report. Declared once so every manifest draws
// from the same vocabulary and the Req 3.4 subset property is obvious by
// construction — every set below is a subset of {look, move, probe, act,
// report}.
var baseMoves = []arena.MoveType{arena.MoveLook, arena.MoveMove, arena.MoveReport}

// withMoves returns baseMoves plus the given extras, de-duplicated and in a
// stable order. It is how each role widens the shared floor without ever
// stepping outside the five MCP tools.
func withMoves(extra ...arena.MoveType) []arena.MoveType {
	seen := make(map[arena.MoveType]struct{}, len(baseMoves)+len(extra))
	out := make([]arena.MoveType, 0, len(baseMoves)+len(extra))
	for _, m := range append(append([]arena.MoveType{}, baseMoves...), extra...) {
		if _, ok := seen[m]; ok {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	return out
}

// member is the full description of one crew slot: its manifest plus the mock
// personality that drives it when a night runs offline. Keeping them together
// means RegisterAll and the policy builder read from one source of truth.
type member struct {
	manifest    sar.Manifest
	personality llm.Personality
}

// redRoster is the Red wraith crew in a fixed, declared order. Allowed sets:
//   - scout     explores and probes for weaknesses — no act (it finds, it does
//     not force).
//   - breacher  forces entry — act for breach/exfiltrate — plus probing to pick
//     a target.
//   - persister holds a foothold and pushes to the vault — act to breach/
//     exfiltrate.
//
// Every set is base (look/move/report) widened with role-appropriate tools, so
// each is a subset of the five MCP tools (Req 3.4).
var redRoster = []member{
	{
		manifest: sar.Manifest{
			ID:       AgentRedScout,
			Team:     arena.TeamRed,
			Role:     sar.RoleScout,
			Persona:  "A thin grey wraith that slips under doors ahead of the others, counting the cold spots. It never forces a lock — it only learns where every lock is weakest, then whispers the way back to the crew.",
			Allowed:  withMoves(arena.MoveProbe),
			Budget:   sar.Budget{Tokens: defaultTokens, Moves: defaultMoves},
			Playbook: sar.PlaybookRef{Team: arena.TeamRed, Version: PlaybookVersion},
		},
		// Naive: the scout drifts and reveals rather than beelining — it is the
		// team's eyes, not its fist.
		personality: llm.Naive,
	},
	{
		manifest: sar.Manifest{
			ID:       AgentRedBreacher,
			Team:     arena.TeamRed,
			Role:     sar.RoleBreacher,
			Persona:  "A heavy, impatient haunting that throws itself at whatever the scout marked. Where it finds a rusty lock or an open window it is already through — it breaches first and apologises never.",
			Allowed:  withMoves(arena.MoveProbe, arena.MoveAct),
			Budget:   sar.Budget{Tokens: defaultTokens, Moves: defaultMoves},
			Playbook: sar.PlaybookRef{Team: arena.TeamRed, Version: PlaybookVersion},
		},
		// Greedy: the breacher drives straight at the vault and exfiltrates at
		// the first opportunity.
		personality: llm.Greedy,
	},
	{
		manifest: sar.Manifest{
			ID:       AgentRedPersister,
			Team:     arena.TeamRed,
			Role:     sar.RolePersister,
			Persona:  "A patient damp presence that settles into a breached room and refuses to leave, sinking slowly toward the cellar. It measures every step before taking it, so that when it reaches the vault nothing has heard it coming.",
			Allowed:  withMoves(arena.MoveProbe, arena.MoveAct),
			Budget:   sar.Budget{Tokens: defaultTokens, Moves: defaultMoves},
			Playbook: sar.PlaybookRef{Team: arena.TeamRed, Version: PlaybookVersion},
		},
		// Cautious: the persister probes before committing — slow, deliberate,
		// hard to catch.
		personality: llm.Cautious,
	},
}

// blueRoster is the Blue hunter crew in a fixed, declared order. Allowed sets:
//   - watcher   sweeps the fog and probes rooms — no act (it watches, it does
//     not ward).
//   - analyst   reads intel and reports patterns — probe to confirm, report to
//     call it out; no act.
//   - responder wards nodes and lays traps — act for trap — plus probing to
//     decide where.
//
// Every set is base (look/move/report) widened with role-appropriate tools, so
// each is a subset of the five MCP tools (Req 3.4).
var blueRoster = []member{
	{
		manifest: sar.Manifest{
			ID:       AgentBlueWatcher,
			Team:     arena.TeamBlue,
			Role:     sar.RoleWatcher,
			Persona:  "A lantern-bearer who walks the manor's dark halls lifting the fog one room at a time, listening for the drip of something that should not be there. It reports every cold draft but never touches the traps.",
			Allowed:  withMoves(arena.MoveProbe),
			Budget:   sar.Budget{Tokens: defaultTokens, Moves: defaultMoves},
			Playbook: sar.PlaybookRef{Team: arena.TeamBlue, Version: PlaybookVersion},
		},
		// Naive: the watcher's job is to look and reveal — simple, steady
		// exploration.
		personality: llm.Naive,
	},
	{
		manifest: sar.Manifest{
			ID:       AgentBlueAnalyst,
			Team:     arena.TeamBlue,
			Role:     sar.RoleAnalyst,
			Persona:  "A quiet reader of the house who recognises a haunting by its footprints — which window was tried, which lock was rattled — and names the pattern aloud so the responder knows where to stand.",
			Allowed:  withMoves(arena.MoveProbe),
			Budget:   sar.Budget{Tokens: defaultTokens, Moves: defaultMoves},
			Playbook: sar.PlaybookRef{Team: arena.TeamBlue, Version: PlaybookVersion},
		},
		// Naive: the analyst probes and reports; it does not ward, so a simple
		// exploring policy fits.
		personality: llm.Naive,
	},
	{
		manifest: sar.Manifest{
			ID:       AgentBlueResponder,
			Team:     arena.TeamBlue,
			Role:     sar.RoleResponder,
			Persona:  "A grim warden who salts the thresholds and sets iron traps in the rooms the analyst flags, planting itself between the wraiths and the cellar stair. It would rather hold one corridor well than chase shadows everywhere.",
			Allowed:  withMoves(arena.MoveProbe, arena.MoveAct),
			Budget:   sar.Budget{Tokens: defaultTokens, Moves: defaultMoves},
			Playbook: sar.PlaybookRef{Team: arena.TeamBlue, Version: PlaybookVersion},
		},
		// Cautious: the responder traps and holds — the defensive signature of
		// the cautious policy.
		personality: llm.Cautious,
	},
}

// RedCrew returns the three Red wraith manifests in a stable order. The returned
// slice and every Allowed slice within it are fresh copies, so a caller may hold
// or mutate them without affecting the package's canonical roster.
func RedCrew() []sar.Manifest { return manifestsOf(redRoster) }

// BlueCrew returns the three Blue hunter manifests in a stable order, with the
// same copy semantics as RedCrew.
func BlueCrew() []sar.Manifest { return manifestsOf(blueRoster) }

// All returns the full six-agent roster, Red first then Blue, in a stable order.
func All() []sar.Manifest {
	out := make([]sar.Manifest, 0, len(redRoster)+len(blueRoster))
	out = append(out, RedCrew()...)
	out = append(out, BlueCrew()...)
	return out
}

// manifestsOf copies the manifests out of a roster, deep-copying each Allowed
// slice so the package's canonical data can never be mutated through a return
// value.
func manifestsOf(roster []member) []sar.Manifest {
	out := make([]sar.Manifest, 0, len(roster))
	for _, mem := range roster {
		m := mem.manifest
		allowed := make([]arena.MoveType, len(m.Allowed))
		copy(allowed, m.Allowed)
		m.Allowed = allowed
		out = append(out, m)
	}
	return out
}

// RegisterAll admits the full roster into a SAR-lite registry, Red then Blue, in
// the roster's stable order. It stops and returns the first registration error
// (wrapped with the offending agent id) so a caller sees exactly which manifest
// was rejected; on success every one of the six agents is registered. It never
// panics — a malformed manifest surfaces as sar.ErrInvalidManifest from
// reg.Register (Req 2.1).
func RegisterAll(reg *sar.Registry) error {
	if reg == nil {
		return fmt.Errorf("crew: nil registry")
	}
	for _, m := range All() {
		if err := reg.Register(m); err != nil {
			return fmt.Errorf("crew: register %q: %w", m.ID, err)
		}
	}
	return nil
}

// personalityByID is the stable mapping from every crew agent id to the mock
// personality that drives it. It is built from the rosters so it can never drift
// out of sync with the manifests. Lookups are keyed (never ranged), so Go's
// map-iteration order cannot affect any decision.
var personalityByID = func() map[arena.AgentID]llm.Personality {
	m := make(map[arena.AgentID]llm.Personality, len(redRoster)+len(blueRoster))
	for _, mem := range append(append([]member{}, redRoster...), blueRoster...) {
		m[mem.manifest.ID] = mem.personality
	}
	return m
}()

// PersonalityFor returns the mock personality assigned to a crew agent and
// whether that agent is part of the roster.
func PersonalityFor(id arena.AgentID) (llm.Personality, bool) {
	p, ok := personalityByID[id]
	return p, ok
}

// crewPolicy routes each crew agent to the mock llm.Policy for its role's
// personality, so a single gm.Policy drives the whole 3v3 night offline. It is
// the reusable form of the teamPolicy pattern used in llm's tests, widened from
// two agents to the full roster. An agent id that is not part of the roster
// times out (recorded by the GM as a pass), which keeps the policy total — it
// never panics on an unexpected id.
type crewPolicy struct {
	// byID holds one constructed policy per known agent id. Each policy carries
	// its own team and personality, so Decide is a simple keyed dispatch.
	byID map[arena.AgentID]*llm.Policy
}

// NewMockPolicy builds a gm.Policy that drives every crew agent on the mock
// provider, routing each agent to a deterministic llm.Policy for its role's
// personality and team. The seed makes every tie-break reproducible: the same
// seed, roster and views always produce the identical night, so a recorded
// ledger replays to the same final state (Req 10.1).
//
// The returned policy is safe to hand straight to gm.GM.RunNight. Agents outside
// the roster are reported as timed out rather than panicking, so a GM registered
// with extra agents still runs.
func NewMockPolicy(seed int64) gm.Policy {
	byID := make(map[arena.AgentID]*llm.Policy, len(redRoster)+len(blueRoster))
	for _, mem := range append(append([]member{}, redRoster...), blueRoster...) {
		byID[mem.manifest.ID] = llm.NewPolicy(mem.personality, mem.manifest.Team, seed)
	}
	return crewPolicy{byID: byID}
}

// Decide dispatches to the per-agent mock policy. An unknown agent id times out
// (the GM records it as a pass), keeping the policy total over any registry.
func (p crewPolicy) Decide(view arena.View, id arena.AgentID, night, turn int) (gm.Decision, error) {
	pol, ok := p.byID[id]
	if !ok {
		return gm.Decision{TimedOut: true}, nil
	}
	return pol.Decide(view, id, night, turn)
}

// StartingActors places the full roster in Localhost Manor for a night: the
// three Red wraiths enter from the porch (outside), the three Blue hunters hold
// the first-floor server room. The slice is sorted by agent id for determinism
// and is freshly built per call, so it can be handed straight to
// arena.NewWorld. Positions are intentionally shared per team — Red massing at
// the entrance, Blue dug in at its foothold — mirroring the manor's default
// two-actor setup widened to the full crew.
func StartingActors(porch, serverRoom arena.NodeID) []arena.Actor {
	actors := []arena.Actor{
		{ID: AgentRedScout, Team: arena.TeamRed, Pos: porch},
		{ID: AgentRedBreacher, Team: arena.TeamRed, Pos: porch},
		{ID: AgentRedPersister, Team: arena.TeamRed, Pos: porch},
		{ID: AgentBlueWatcher, Team: arena.TeamBlue, Pos: serverRoom},
		{ID: AgentBlueAnalyst, Team: arena.TeamBlue, Pos: serverRoom},
		{ID: AgentBlueResponder, Team: arena.TeamBlue, Pos: serverRoom},
	}
	sort.Slice(actors, func(i, j int) bool { return actors[i].ID < actors[j].ID })
	return actors
}
