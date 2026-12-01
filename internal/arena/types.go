// Package arena holds the deterministic simulation of Localhost Manor.
//
// The arena is the single source of truth for what actually happens during a
// night. Agents never touch it directly; the Game Master validates and applies
// their moves here. Determinism is the defining constraint of this package:
// given the same seed and the same sequence of moves, Apply must always produce
// the identical final World state. To uphold that, nothing in this package may
// read the wall clock or let Go's randomized map-iteration order influence an
// outcome. Any iteration that affects state walks a sorted slice instead.
//
// This package defines the World structure and its mechanics only. The concrete
// Localhost Manor map (nodes, edges, the vulnerability catalog) is data that
// lives in package manor and is loaded into a World at construction time.
//
// Engine packages like this one must not import llm, web, or crew.
package arena

// Team identifies which side an actor or view belongs to.
type Team string

const (
	// TeamRed is the attacking crew (the wraiths) trying to breach the vault.
	TeamRed Team = "red"
	// TeamBlue is the defending crew (the hunters) exploring and warding the manor.
	TeamBlue Team = "blue"
	// TeamNeutral is used for non-aligned actors and views (e.g. an observer).
	TeamNeutral Team = "neutral"
)

// NodeID is the typed identifier for a room/service node. IDs are never passed
// as bare strings across package boundaries.
type NodeID string

// AgentID is the typed identifier for an actor (a crew member agent). IDs are
// never passed as bare strings across package boundaries.
type AgentID string

// MoveType is one of the five Arena actions exposed to agents as MCP tools.
// The set is closed: look, move, probe, act, report. No other move type exists.
type MoveType string

const (
	// MoveLook observes the actor's current surroundings (produces a view, no
	// change to world state).
	MoveLook MoveType = "look"
	// MoveMove relocates the actor to an adjacent node (or keeps it in place).
	MoveMove MoveType = "move"
	// MoveProbe inspects a target node for vulnerabilities and traps.
	MoveProbe MoveType = "probe"
	// MoveAct performs a themed action against a target (breach, exfiltrate,
	// set a trap, etc.) resolved against world state.
	MoveAct MoveType = "act"
	// MoveReport emits narration/intel; it never changes world state.
	MoveReport MoveType = "report"
)

// ActKind names the concrete action carried by a MoveAct. It is only meaningful
// when Move.Type == MoveAct.
type ActKind string

const (
	// ActNone is the zero value; a MoveAct with no kind is rejected.
	ActNone ActKind = ""
	// ActBreach attempts to breach the target node (Red). Succeeds only on a
	// node with an exploitable vulnerability.
	ActBreach ActKind = "breach"
	// ActExfiltrate attempts to steal the customer data; valid only when a Red
	// actor is on the vault. This is the Red win condition.
	ActExfiltrate ActKind = "exfiltrate"
	// ActTrap places a Blue trap (a ward) on the actor's current node. Traps are
	// hidden from Red's view. A trapped room is sealed against Red: a Red actor
	// can neither move into it nor breach it (the Arena rejects either with the
	// reason "trapped"). Red cannot see the ward, so it walks into it blind.
	ActTrap ActKind = "trap"
)

// Vulnerability is a reference to a weakness sited on a node. The rich catalog
// (themed labels, real-security meaning, exploit classes) lives in package
// manor; the arena only needs enough to resolve a breach deterministically.
type Vulnerability struct {
	// ID identifies the vulnerability within the catalog, e.g. "exposed-admin-port".
	ID string
	// Class groups vulnerabilities by the kind of move that exploits them. The
	// GM uses this for novelty detection; the arena treats it as opaque data.
	Class string
	// Exploited is set once a successful breach has consumed this weakness.
	Exploited bool
}

// Node is a single room/service in the manor. The arena owns its mutable state
// (revealed, breached, trapped); the static shape (name, neighbors, vault flag)
// is supplied at construction.
type Node struct {
	// ID is the stable identifier for the node.
	ID NodeID
	// Name is a human-readable label (themed), e.g. "2nd-floor window".
	Name string
	// Neighbors lists adjacent node IDs. Stored sorted so any iteration that
	// influences state is deterministic.
	Neighbors []NodeID
	// IsVault marks the customer-data vault: Red's exfiltration target.
	IsVault bool
	// RevealedByBlue is true once Blue has explored (looked at) this node. Blue
	// cannot see nodes it has not revealed (fog of war).
	RevealedByBlue bool
	// Breached is true once Red has successfully breached this node.
	Breached bool
	// Trapped is true once Blue has placed a trap here. Hidden from Red's view.
	Trapped bool
	// Vuln is the vulnerability sited on this node, if any.
	Vuln *Vulnerability
}

// Actor is a crew member present in the world at a position.
type Actor struct {
	// ID is the agent identifier.
	ID AgentID
	// Team is the side the actor belongs to.
	Team Team
	// Pos is the node the actor currently occupies.
	Pos NodeID
}

// Move is a typed action submitted for resolution. Fields beyond Actor and Type
// are interpreted according to Type; unused fields are ignored.
type Move struct {
	// Actor is the agent making the move.
	Actor AgentID
	// Type is which of the five actions this is.
	Type MoveType
	// Target is the node the move concerns (destination for move, inspected node
	// for probe, acted-upon node for act). Empty for look/report and for an act
	// that defaults to the actor's current node.
	Target NodeID
	// Kind refines a MoveAct. Ignored for other move types.
	Kind ActKind
	// Text carries free-form content for a report. Ignored for other move types.
	Text string
}

// Outcome is the result of applying a move. It is always returned, even for a
// rejected move: the arena never panics on agent input. When Accepted is false
// the World is left unchanged and Apply also returns a wrapped error.
type Outcome struct {
	// Accepted reports whether the move was legal and applied.
	Accepted bool
	// Reason is a short machine-stable code, e.g. "ok", "not-adjacent",
	// "no-vulnerability", "unknown-actor". Suitable for ledger bodies.
	Reason string
	// Changed names the kinds of state that changed, e.g. "moved", "revealed",
	// "breached", "trapped", "exfiltrated". Empty when nothing changed.
	Changed []string
	// VaultBreached is true when this move caused a Red exfiltration from the
	// vault — the Red win condition. The GM reads this to end the night.
	VaultBreached bool
}

// NodeView is the fog-filtered projection of a single node for one team.
type NodeView struct {
	ID        NodeID
	Name      string
	Neighbors []NodeID
	IsVault   bool
	Breached  bool
	// Trapped is only ever true in a Blue (or neutral) view; Red never sees traps.
	Trapped bool
	// HasVuln reports whether a vulnerability is sited here (its details stay in
	// the catalog).
	HasVuln bool
}

// ActorView is the projection of an actor visible to a team.
type ActorView struct {
	ID   AgentID
	Team Team
	Pos  NodeID
}

// View is what one team is allowed to know about the world: fog of war for Blue
// (no unrevealed nodes) and trap concealment for Red (no Blue traps).
type View struct {
	// Team is the perspective this view was built for.
	Team Team
	// Nodes are the visible nodes, ordered by NodeID for deterministic rendering.
	Nodes []NodeView
	// Actors are the actors visible to this team, ordered by AgentID.
	Actors []ActorView
}
