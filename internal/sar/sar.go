// Package sar is the SAR-lite agent runtime: a small registry that gives every
// agent a strict, enforced contract.
//
// Three invariants define this package and they are enforced structurally, not
// by convention:
//
//  1. Registration requires a complete manifest. An agent cannot enter the
//     runtime without an id, team, role, persona, at least one allowed move
//     type, a budget, and a playbook reference (Req 2.1). Registration with a
//     field missing returns a wrapped error; it never panics.
//
//  2. Lifecycle transitions are GM-only and ordered. The legal order is
//     Registered → Ready → Active → Suspended → Retired, with Suspended able to
//     resume to Active and either Active or Suspended able to Retire. Every
//     transition method hangs off a *GMAuthority capability that only
//     NewRegistry hands out. There is no exported way to transition an agent
//     without holding that authority, so "initiated by the GM" is a property of
//     the type system rather than a runtime check (Req 2.2).
//
//  3. No direct agent-to-agent channel exists. Agents are inert data held by the
//     registry; there is no Send method on any agent type and no channel that
//     joins two agents. The only delivery path is GMAuthority.Route, which the
//     GM owns. A message therefore always travels through the GM envelope
//     channel, at every point in a session (Req 2.3).
//
// Determinism: the registry stores agents in a map but never lets Go's
// randomized map iteration influence an outcome. Any method that enumerates
// agents (AgentIDs) walks a sorted slice, and nothing here reads the wall clock.
//
// This package may depend on arena for the typed ids (AgentID, Team, MoveType)
// and on encoding/json for envelope payloads. It must not import gm, llm, web or
// crew; gm imports sar, not the other way around.
package sar

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"ward-and-wraith/internal/arena"
)

// Role is the job an agent performs on its team. Red fields a scout, a breacher
// and a persister; Blue fields a watcher, an analyst and a responder; coach,
// narrator and caster are team-neutral support roles.
type Role string

const (
	// RoleScout is the Red role that explores and finds weaknesses.
	RoleScout Role = "scout"
	// RoleBreacher is the Red role that exploits weaknesses to breach nodes.
	RoleBreacher Role = "breacher"
	// RolePersister is the Red role that holds and deepens a foothold.
	RolePersister Role = "persister"
	// RoleWatcher is the Blue role that explores the manor and watches for Red.
	RoleWatcher Role = "watcher"
	// RoleAnalyst is the Blue role that interprets intel and spots patterns.
	RoleAnalyst Role = "analyst"
	// RoleResponder is the Blue role that wards nodes and sets traps.
	RoleResponder Role = "responder"
	// RoleCoach rewrites its team's playbook during the morning loop.
	RoleCoach Role = "coach"
	// RoleNarrator speaks the horror narration at dusk and dawn.
	RoleNarrator Role = "narrator"
	// RoleCaster calls the live action during a night.
	RoleCaster Role = "caster"
)

// validRoles is the closed set of roles. Registration rejects anything outside
// it so a manifest cannot smuggle in an unknown role.
var validRoles = map[Role]struct{}{
	RoleScout: {}, RoleBreacher: {}, RolePersister: {},
	RoleWatcher: {}, RoleAnalyst: {}, RoleResponder: {},
	RoleCoach: {}, RoleNarrator: {}, RoleCaster: {},
}

// PlaybookRef points at the exact playbook version an agent was registered with.
// Playbook files are immutable, so a team plus a version number identifies one
// unambiguously.
type PlaybookRef struct {
	// Team is the side the playbook belongs to.
	Team arena.Team
	// Version is the monotonically increasing playbook version (v1, v2, ...).
	// A valid reference has Version >= 1.
	Version int
}

// valid reports whether the reference names a real playbook.
func (p PlaybookRef) valid() bool {
	switch p.Team {
	case arena.TeamRed, arena.TeamBlue, arena.TeamNeutral:
	default:
		return false
	}
	return p.Version >= 1
}

// Budget caps what an agent may consume in a single night: an LLM token
// allowance and a move allowance. The guardrail that actually rejects moves and
// records the rejection lives in gm (task 5.2); the helpers here only model the
// accounting so gm has a single place to draw it down.
type Budget struct {
	// Tokens is the remaining LLM token allowance for the night.
	Tokens int
	// Moves is the remaining number of moves the agent may submit this night.
	Moves int
}

// valid reports whether the budget is a usable allowance (nothing negative).
func (b Budget) valid() bool {
	return b.Tokens >= 0 && b.Moves >= 0
}

// CanSpend reports whether the budget can cover tokens and moves without going
// negative. It mutates nothing.
func (b Budget) CanSpend(tokens, moves int) bool {
	return tokens >= 0 && moves >= 0 && b.Tokens >= tokens && b.Moves >= moves
}

// Spend returns a new Budget with tokens and moves deducted, and reports whether
// the deduction was affordable. On an unaffordable spend the original budget is
// returned unchanged and ok is false, so a caller can never drive a budget
// negative by accident.
func (b Budget) Spend(tokens, moves int) (Budget, bool) {
	if !b.CanSpend(tokens, moves) {
		return b, false
	}
	return Budget{Tokens: b.Tokens - tokens, Moves: b.Moves - moves}, true
}

// Manifest is the strict contract an agent presents at registration. Every field
// is required; see Register for the validation rules.
type Manifest struct {
	// ID is the typed agent identifier.
	ID arena.AgentID
	// Team is the side the agent plays for.
	Team arena.Team
	// Role is the job the agent performs.
	Role Role
	// Persona is the free-text character/voice the agent adopts in prompts.
	Persona string
	// Allowed is the set of move types this agent may ever submit. Must be
	// non-empty and every entry must be one of the five Arena move types.
	Allowed []arena.MoveType
	// Budget is the per-night token and move allowance.
	Budget Budget
	// Playbook references the immutable playbook version the agent runs.
	Playbook PlaybookRef
}

// State is a position in the agent lifecycle. Zero value is Registered.
type State int

const (
	// Registered is the initial state immediately after a manifest is accepted.
	Registered State = iota
	// Ready means the agent has been prepared for a night but is not yet acting.
	Ready
	// Active means the agent is taking turns in the current night.
	Active
	// Suspended means the agent is temporarily halted (e.g. on a whistle) and
	// may later resume to Active.
	Suspended
	// Retired is the terminal state; a retired agent takes no further part.
	Retired
)

// String renders the state name for ledger bodies and debugging.
func (s State) String() string {
	switch s {
	case Registered:
		return "Registered"
	case Ready:
		return "Ready"
	case Active:
		return "Active"
	case Suspended:
		return "Suspended"
	case Retired:
		return "Retired"
	default:
		return fmt.Sprintf("State(%d)", int(s))
	}
}

// legalTransitions is the full lifecycle graph. A transition is permitted only
// if the destination appears in the source state's entry. The spine follows the
// required order Registered → Ready → Active → Suspended → Retired; Suspended
// may resume to Active, and both Active and Suspended may retire.
var legalTransitions = map[State]map[State]struct{}{
	Registered: {Ready: {}},
	Ready:      {Active: {}},
	Active:     {Suspended: {}, Retired: {}},
	Suspended:  {Active: {}, Retired: {}},
	Retired:    {},
}

// canTransition reports whether moving from `from` to `to` is a legal ordered
// transition.
func canTransition(from, to State) bool {
	_, ok := legalTransitions[from][to]
	return ok
}

// EnvType classifies an envelope's intent.
type EnvType string

const (
	// EnvMove carries a proposed Arena move toward the GM.
	EnvMove EnvType = "move"
	// EnvObserve carries an observation/view request or result.
	EnvObserve EnvType = "observe"
	// EnvReport carries narration or intel.
	EnvReport EnvType = "report"
)

// valid reports whether the envelope type is one of the known kinds.
func (t EnvType) valid() bool {
	switch t {
	case EnvMove, EnvObserve, EnvReport:
		return true
	default:
		return false
	}
}

// Envelope is the only unit of agent-to-agent communication. It names a sender
// and recipient but carries no transport of its own: an envelope is inert data
// that the GM routes through the registry. There is deliberately no method on
// Envelope (or on any agent) that sends it anywhere.
type Envelope struct {
	// From is the sending agent.
	From arena.AgentID
	// To is the intended recipient agent.
	To arena.AgentID
	// Night is the night number this envelope belongs to.
	Night int
	// Turn is the turn within the night.
	Turn int
	// Type classifies the envelope.
	Type EnvType
	// Payload is the opaque body, interpreted according to Type.
	Payload json.RawMessage
	// TraceID ties the envelope to a trace for debugging and the ledger.
	TraceID string
}

// Errors returned by the runtime. Callers match on these with errors.Is.
var (
	// ErrInvalidManifest means a registration manifest was missing a required
	// field or carried an invalid value.
	ErrInvalidManifest = errors.New("sar: invalid manifest")
	// ErrDuplicateAgent means an agent with the same id was already registered.
	ErrDuplicateAgent = errors.New("sar: duplicate agent")
	// ErrUnknownAgent means the referenced agent id is not registered.
	ErrUnknownAgent = errors.New("sar: unknown agent")
	// ErrIllegalTransition means a lifecycle transition violated the allowed
	// order.
	ErrIllegalTransition = errors.New("sar: illegal lifecycle transition")
	// ErrUnauthorized means a lifecycle transition or routing call was made
	// without a GM authority bound to the owning registry.
	ErrUnauthorized = errors.New("sar: operation not authorized by the game master")
	// ErrUndeliverable means an envelope could not be routed (bad type, unknown
	// sender, or unknown recipient).
	ErrUndeliverable = errors.New("sar: envelope undeliverable")
)

// agent is the registry's private record for one registered agent. Agents are
// never handed out by reference, so no code outside the registry can mutate a
// lifecycle state or reach into another agent's inbox.
type agent struct {
	manifest Manifest
	state    State
	inbox    []Envelope
}

// Registry is the SAR-lite agent runtime. It owns every registered agent, their
// lifecycle states and their mailboxes. It performs no privileged operation on
// its own: lifecycle transitions and envelope routing are only reachable through
// the *GMAuthority that NewRegistry returns.
type Registry struct {
	agents map[arena.AgentID]*agent
	// auth is the single authority bound to this registry. It is compared by
	// pointer identity so a GMAuthority minted for one registry cannot drive
	// another.
	auth *GMAuthority
}

// GMAuthority is the capability that proves a caller is acting as the Game
// Master. Its zero value is inert: every method checks that the authority is
// bound to its owning registry, so a GMAuthority{} literal grants nothing. The
// only way to obtain a usable authority is NewRegistry, which models "initiated
// by the GM" structurally — no other package can forge one.
type GMAuthority struct {
	owner *Registry
}

// NewRegistry creates an empty runtime and the single GM authority bound to it.
// The caller (the GM) keeps the authority; anyone else holds only the Registry
// and therefore can register and inspect agents but can never transition a
// lifecycle or route an envelope.
func NewRegistry() (*Registry, *GMAuthority) {
	r := &Registry{agents: make(map[arena.AgentID]*agent)}
	a := &GMAuthority{owner: r}
	r.auth = a
	return r, a
}

// bound reports whether this authority governs registry r. A nil authority or
// one minted for a different registry is not bound.
func (a *GMAuthority) bound(r *Registry) bool {
	return a != nil && r != nil && a.owner == r && r.auth == a
}

// Register validates a manifest and admits the agent in the Registered state.
// Every manifest field is required: a missing id, an unknown team or role, an
// empty persona, an empty or malformed allowed-move list, a negative budget, or
// an invalid playbook reference each yields ErrInvalidManifest. Registering an
// id that already exists yields ErrDuplicateAgent. Registration never panics on
// bad input (Req 2.1).
func (r *Registry) Register(m Manifest) error {
	if err := validateManifest(m); err != nil {
		return err
	}
	if _, exists := r.agents[m.ID]; exists {
		return fmt.Errorf("%w: %q", ErrDuplicateAgent, m.ID)
	}
	// Copy the allowed slice so a later mutation by the caller cannot widen the
	// agent's permissions after registration.
	allowed := make([]arena.MoveType, len(m.Allowed))
	copy(allowed, m.Allowed)
	m.Allowed = allowed
	r.agents[m.ID] = &agent{manifest: m, state: Registered}
	return nil
}

// validateManifest enforces the Req 2.1 completeness contract.
func validateManifest(m Manifest) error {
	if m.ID == "" {
		return fmt.Errorf("%w: missing id", ErrInvalidManifest)
	}
	switch m.Team {
	case arena.TeamRed, arena.TeamBlue, arena.TeamNeutral:
	default:
		return fmt.Errorf("%w: invalid team %q for agent %q", ErrInvalidManifest, m.Team, m.ID)
	}
	if _, ok := validRoles[m.Role]; !ok {
		return fmt.Errorf("%w: invalid role %q for agent %q", ErrInvalidManifest, m.Role, m.ID)
	}
	if m.Persona == "" {
		return fmt.Errorf("%w: missing persona for agent %q", ErrInvalidManifest, m.ID)
	}
	if len(m.Allowed) == 0 {
		return fmt.Errorf("%w: no allowed move types for agent %q", ErrInvalidManifest, m.ID)
	}
	for _, mt := range m.Allowed {
		if !knownMove(mt) {
			return fmt.Errorf("%w: unknown allowed move %q for agent %q", ErrInvalidManifest, mt, m.ID)
		}
	}
	if !m.Budget.valid() {
		return fmt.Errorf("%w: negative budget for agent %q", ErrInvalidManifest, m.ID)
	}
	if !m.Playbook.valid() {
		return fmt.Errorf("%w: invalid playbook reference for agent %q", ErrInvalidManifest, m.ID)
	}
	return nil
}

// knownMove reports whether mt is one of the five Arena move types.
func knownMove(mt arena.MoveType) bool {
	switch mt {
	case arena.MoveLook, arena.MoveMove, arena.MoveProbe, arena.MoveAct, arena.MoveReport:
		return true
	default:
		return false
	}
}

// State returns the current lifecycle state of an agent and whether it is
// registered. Reading state needs no authority; only changing it does.
func (r *Registry) State(id arena.AgentID) (State, bool) {
	a, ok := r.agents[id]
	if !ok {
		return Registered, false
	}
	return a.state, true
}

// Manifest returns a copy of an agent's manifest and whether it is registered.
// The copy's Allowed slice is independent so callers cannot mutate the agent.
func (r *Registry) Manifest(id arena.AgentID) (Manifest, bool) {
	a, ok := r.agents[id]
	if !ok {
		return Manifest{}, false
	}
	m := a.manifest
	allowed := make([]arena.MoveType, len(m.Allowed))
	copy(allowed, m.Allowed)
	m.Allowed = allowed
	return m, true
}

// AgentIDs returns every registered agent id in sorted order. Sorting keeps any
// downstream iteration deterministic regardless of map order.
func (r *Registry) AgentIDs() []arena.AgentID {
	ids := make([]arena.AgentID, 0, len(r.agents))
	for id := range r.agents {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// Len reports how many agents are registered.
func (r *Registry) Len() int { return len(r.agents) }

// Transition moves an agent from its current state to `to`. It is a method on
// GMAuthority, not on Registry, so a caller must hold the authority the registry
// handed out at construction — this is how "initiated by the GM" is enforced
// (Req 2.2). The transition must also obey the allowed order or it is rejected
// with ErrIllegalTransition; an unknown agent yields ErrUnknownAgent; an
// authority not bound to the registry yields ErrUnauthorized.
func (a *GMAuthority) Transition(r *Registry, id arena.AgentID, to State) error {
	if !a.bound(r) {
		return ErrUnauthorized
	}
	ag, ok := r.agents[id]
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownAgent, id)
	}
	if ag.state == to {
		return fmt.Errorf("%w: agent %q already in %s", ErrIllegalTransition, id, to)
	}
	if !canTransition(ag.state, to) {
		return fmt.Errorf("%w: agent %q %s -> %s", ErrIllegalTransition, id, ag.state, to)
	}
	ag.state = to
	return nil
}

// Route delivers an envelope from its sender to its recipient by appending it to
// the recipient's inbox inside the registry. It is the only path an envelope can
// travel, and it is a method on GMAuthority, so every agent-to-agent message
// necessarily passes through the GM (Req 2.3). There is no direct channel
// between agents anywhere in this package.
//
// Routing rejects an envelope whose type is unknown or whose sender or recipient
// is not registered, with ErrUndeliverable. An authority not bound to the
// registry yields ErrUnauthorized.
func (a *GMAuthority) Route(r *Registry, env Envelope) error {
	if !a.bound(r) {
		return ErrUnauthorized
	}
	if !env.Type.valid() {
		return fmt.Errorf("%w: bad envelope type %q", ErrUndeliverable, env.Type)
	}
	if _, ok := r.agents[env.From]; !ok {
		return fmt.Errorf("%w: unknown sender %q", ErrUndeliverable, env.From)
	}
	to, ok := r.agents[env.To]
	if !ok {
		return fmt.Errorf("%w: unknown recipient %q", ErrUndeliverable, env.To)
	}
	to.inbox = append(to.inbox, env)
	return nil
}

// Inbox drains and returns every envelope queued for an agent, in delivery
// order, and clears the agent's mailbox. It is a method on GMAuthority because
// only the GM mediates delivery; an agent never reads another agent's mailbox
// and never holds a channel to one. An unknown agent yields ErrUnknownAgent and
// an unbound authority yields ErrUnauthorized.
func (a *GMAuthority) Inbox(r *Registry, id arena.AgentID) ([]Envelope, error) {
	if !a.bound(r) {
		return nil, ErrUnauthorized
	}
	ag, ok := r.agents[id]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownAgent, id)
	}
	out := ag.inbox
	ag.inbox = nil
	return out, nil
}

// PeekInbox reports how many envelopes are waiting for an agent without draining
// them. Useful for assertions and the GM turn loop. An unknown agent yields
// ErrUnknownAgent and an unbound authority yields ErrUnauthorized.
func (a *GMAuthority) PeekInbox(r *Registry, id arena.AgentID) (int, error) {
	if !a.bound(r) {
		return 0, ErrUnauthorized
	}
	ag, ok := r.agents[id]
	if !ok {
		return 0, fmt.Errorf("%w: %q", ErrUnknownAgent, id)
	}
	return len(ag.inbox), nil
}
