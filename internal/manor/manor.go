// Package manor holds the static Localhost Manor map: the fixed set of rooms
// (nodes), the corridors that connect them (edges), and the hidden
// vulnerabilities sited on specific rooms. It is data, not mechanics — the
// deterministic simulation lives in package arena, and a manor map is loaded
// into an arena.World at construction time (Requirement 1.1).
//
// Localhost Manor is deliberately shabby: a 14-room house over a cellar, a
// ground floor, two upper floors and a forgotten annex, with the customer-data
// vault buried in the cellar as Red's win condition. Every weakness carries two
// labels that travel together (per steering): a horror ThemedLabel the audience
// sees and a RealMeaning naming the actual security flaw (Requirement 1.2).
//
// Determinism is a house rule. The node slice this package returns is sorted by
// ID and every neighbour list is sorted, so nothing downstream can be perturbed
// by Go's randomized map-iteration order. The catalog is likewise returned in a
// stable, declared order.
//
// Dependency direction: manor may import arena; it must never import llm, web,
// crew, or gm. It sits on the engine side of the wall.
package manor

import (
	"fmt"
	"sort"

	"ward-and-wraith/internal/arena"
)

// Node IDs for every room in Localhost Manor. IDs are namespaced by floor so a
// reader can place a room at a glance: cellar.*, ground.*, floor1.*, floor2.*.
// They are the stable identity of a room; the themed Name may read differently.
const (
	// NodeBoilerRoom is the cellar service layer — the first room beneath the house.
	NodeBoilerRoom arena.NodeID = "cellar.boiler"
	// NodeSecretPassage is the cellar's undocumented debug passage.
	NodeSecretPassage arena.NodeID = "cellar.passage"
	// NodeVault is the customer-data vault: Red's exfiltration target.
	NodeVault arena.NodeID = "cellar.vault"

	// NodePorch is the ground-floor entrance, where Red enters from outside.
	NodePorch arena.NodeID = "ground.porch"
	// NodeLobby is the ground-floor hall connecting the porch inward.
	NodeLobby arena.NodeID = "ground.lobby"
	// NodeKitchen is a ground-floor service room.
	NodeKitchen arena.NodeID = "ground.kitchen"
	// NodeAnnex is the forgotten ground-floor annex (abandoned legacy service).
	NodeAnnex arena.NodeID = "ground.annex"

	// NodeOffice is a first-floor room.
	NodeOffice arena.NodeID = "floor1.office"
	// NodeServerRoom is the first-floor server room; Blue's starting foothold.
	NodeServerRoom arena.NodeID = "floor1.server"
	// NodeMeetingRoom is a first-floor room (secrets pass through chat here).
	NodeMeetingRoom arena.NodeID = "floor1.meeting"
	// NodeServantsQuarters is the first-floor servants' quarters (internal API).
	NodeServantsQuarters arena.NodeID = "floor1.servants"

	// NodeMasterBedroom is a second-floor room (an unpatched, rusty lock).
	NodeMasterBedroom arena.NodeID = "floor2.master"
	// NodeArchive is a second-floor archive room (the key under the mat is filed here).
	NodeArchive arena.NodeID = "floor2.archive"
	// NodeWindow is the second-floor window (exposed admin port).
	NodeWindow arena.NodeID = "floor2.window"
)

// Vulnerability IDs. These match the Class/ID the arena stores and the GM uses
// for novelty detection; the full themed/real catalog is in Catalog.
const (
	VulnExposedAdminPort  = "exposed-admin-port"
	VulnHardcodedKey      = "hardcoded-key"
	VulnUnauthInternalAPI = "unauth-internal-api"
	VulnAbandonedLegacy   = "abandoned-legacy-service"
	VulnDebugEndpoint     = "debug-endpoint"
	VulnSecretsInChat     = "secrets-in-chat"
	VulnUnpatchedLibrary  = "unpatched-library"
	VulnVaultCustomerData = "vault-customer-data"
)

// Vuln is the rich Localhost Manor vulnerability catalog entry: the themed label
// the audience reads and the real security meaning it stands for, travelling
// together (steering). It is distinct from arena.Vulnerability, which is the
// slim engine-facing struct the simulation resolves breaches against. Downstream
// consumers (commentary, the GM's novelty check) read this catalog; the arena
// only ever sees the slim projection produced by Slim.
type Vuln struct {
	// ID is the stable catalog identifier, e.g. "exposed-admin-port". It is the
	// same string carried into arena.Vulnerability.ID.
	ID string
	// Node is the room this weakness is sited on.
	Node arena.NodeID
	// Class groups weaknesses by the kind of move that exploits them. The GM
	// uses the class for novelty detection; the arena treats it as opaque data.
	Class string
	// ExploitMove is the concrete arena action that exploits this weakness. For
	// every manor weakness except the vault that is ActBreach; the vault is
	// taken with ActExfiltrate, which is the Red win condition.
	ExploitMove arena.ActKind
	// RealMeaning names the actual security flaw, e.g. "admin console port
	// exposed to the public internet".
	RealMeaning string
	// ThemedLabel is the horror-flavoured label, e.g. "2nd-floor window".
	ThemedLabel string
}

// Slim projects a catalog entry to the arena-facing struct the simulation
// resolves breaches against. The rich themed/real detail stays in the catalog.
func (v Vuln) Slim() arena.Vulnerability {
	return arena.Vulnerability{ID: v.ID, Class: v.Class}
}

// catalog is the canonical, ordered list of every Localhost Manor weakness. It
// includes all eight vulnerabilities required by Requirement 1.2, each with a
// non-empty themed label and real meaning. Order here is the stable order
// Catalog returns.
var catalog = []Vuln{
	{
		ID:          VulnExposedAdminPort,
		Node:        NodeWindow,
		Class:       "network-exposure",
		ExploitMove: arena.ActBreach,
		ThemedLabel: "2nd-floor window",
		RealMeaning: "admin console port left exposed to the public internet",
	},
	{
		ID:          VulnHardcodedKey,
		Node:        NodeArchive,
		Class:       "credential-leak",
		ExploitMove: arena.ActBreach,
		ThemedLabel: "key under the mat",
		RealMeaning: "hardcoded API key committed into the service source",
	},
	{
		ID:          VulnUnauthInternalAPI,
		Node:        NodeServantsQuarters,
		Class:       "broken-auth",
		ExploitMove: arena.ActBreach,
		ThemedLabel: "servants' entrance",
		RealMeaning: "internal API reachable with no authentication",
	},
	{
		ID:          VulnAbandonedLegacy,
		Node:        NodeAnnex,
		Class:       "legacy-service",
		ExploitMove: arena.ActBreach,
		ThemedLabel: "the annex",
		RealMeaning: "abandoned legacy service still running and routable",
	},
	{
		ID:          VulnDebugEndpoint,
		Node:        NodeSecretPassage,
		Class:       "debug-surface",
		ExploitMove: arena.ActBreach,
		ThemedLabel: "the secret passage",
		RealMeaning: "undocumented debug endpoint shipped to production",
	},
	{
		ID:          VulnSecretsInChat,
		Node:        NodeMeetingRoom,
		Class:       "secret-sprawl",
		ExploitMove: arena.ActBreach,
		ThemedLabel: "notes between servants",
		RealMeaning: "secrets pasted into team chat history",
	},
	{
		ID:          VulnUnpatchedLibrary,
		Node:        NodeMasterBedroom,
		Class:       "vulnerable-dependency",
		ExploitMove: arena.ActBreach,
		ThemedLabel: "the rusty lock",
		RealMeaning: "a dependency pinned to a version with a known CVE",
	},
	{
		ID:          VulnVaultCustomerData,
		Node:        NodeVault,
		Class:       "data-exfiltration",
		ExploitMove: arena.ActExfiltrate,
		ThemedLabel: "the vault",
		RealMeaning: "datastore holding customer PII — Red's exfiltration target",
	},
}

// Catalog returns a copy of the rich Localhost Manor vulnerability catalog in a
// stable declared order: all eight weaknesses with both their themed label and
// real security meaning. Later components (commentary, the GM) read this to pair
// the horror narration with its real-security explanation.
func Catalog() []Vuln {
	out := make([]Vuln, len(catalog))
	copy(out, catalog)
	return out
}

// edges declares the corridors of Localhost Manor as unordered room pairs. Each
// pair becomes a symmetric adjacency when the map is built, so corridors are
// two-way by construction. Red enters at the porch; the only route down to the
// vault runs porch → lobby → … → the cellar, so the vault is deep in the house.
var edges = [][2]arena.NodeID{
	// Ground floor spine: the porch opens into the lobby, which branches to the
	// kitchen and the forgotten annex.
	{NodePorch, NodeLobby},
	{NodeLobby, NodeKitchen},
	{NodeLobby, NodeAnnex},

	// Stairs up: the lobby climbs to the first-floor server room and office.
	{NodeLobby, NodeServerRoom},
	{NodeServerRoom, NodeOffice},
	{NodeServerRoom, NodeMeetingRoom},
	{NodeMeetingRoom, NodeServantsQuarters},

	// Second floor, reached from the first-floor landing (office).
	{NodeOffice, NodeArchive},
	{NodeArchive, NodeMasterBedroom},
	{NodeArchive, NodeWindow},

	// Down to the cellar: the kitchen hides the stair to the boiler room, which
	// opens onto the secret passage and, finally, the vault.
	{NodeKitchen, NodeBoilerRoom},
	{NodeBoilerRoom, NodeSecretPassage},
	{NodeSecretPassage, NodeVault},
	// The annex also backs onto the boiler room — a shabby shortcut nobody
	// remembered to wall off.
	{NodeAnnex, NodeBoilerRoom},
}

// roomNames maps each node ID to its themed, human-readable room name. The slim
// arena Node carries this as its Name.
var roomNames = map[arena.NodeID]string{
	NodeBoilerRoom:       "Boiler Room",
	NodeSecretPassage:    "Secret Passage",
	NodeVault:            "The Vault",
	NodePorch:            "Porch",
	NodeLobby:            "Lobby",
	NodeKitchen:          "Kitchen",
	NodeAnnex:            "Annex",
	NodeOffice:           "Office",
	NodeServerRoom:       "Server Room",
	NodeMeetingRoom:      "Meeting Room",
	NodeServantsQuarters: "Servants' Quarters",
	NodeMasterBedroom:    "Master Bedroom",
	NodeArchive:          "Archive",
	NodeWindow:           "2nd-floor Window",
}

// Starting-actor IDs. A faithful-but-minimal setup for the map task: one Red
// wraith entering from the porch and one Blue hunter holding the server room.
// The full three-roles-per-team crew arrives with a later task; the map itself
// only needs a valid pair of actors to build a playable World.
const (
	// AgentRedWraith is the attacking crew member, entering from outside.
	AgentRedWraith arena.AgentID = "red-wraith"
	// AgentBlueHunter is the defending crew member, starting inside the house.
	AgentBlueHunter arena.AgentID = "blue-hunter"
)

// Map returns the static Localhost Manor as the slim data an arena.World is
// built from: the room nodes (with themed names, sorted neighbours and the
// vault flag) and the vulnerabilities to site on them keyed by room. The node
// slice is sorted by ID and every neighbour list is sorted, so the result is
// independent of map-iteration order (determinism).
//
// The returned slice and map are freshly built on every call; callers may hold
// and mutate them without affecting the package's canonical data.
func Map() ([]arena.Node, map[arena.NodeID]arena.Vulnerability) {
	// Collect every node ID that appears as a room name, then sort before use
	// so the returned slice order never depends on map-iteration order.
	ids := make([]arena.NodeID, 0, len(roomNames))
	for id := range roomNames {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	// Build symmetric adjacency from the undirected edge list.
	adj := make(map[arena.NodeID][]arena.NodeID, len(ids))
	for _, e := range edges {
		a, b := e[0], e[1]
		adj[a] = append(adj[a], b)
		adj[b] = append(adj[b], a)
	}

	nodes := make([]arena.Node, 0, len(ids))
	for _, id := range ids {
		neighbors := append([]arena.NodeID(nil), adj[id]...)
		sort.Slice(neighbors, func(i, j int) bool { return neighbors[i] < neighbors[j] })
		nodes = append(nodes, arena.Node{
			ID:        id,
			Name:      roomNames[id],
			Neighbors: neighbors,
			IsVault:   id == NodeVault,
		})
	}

	// Siting vulnerabilities is a keyed assignment, so iteration order of the
	// catalog slice (which is itself a fixed, declared order) is irrelevant.
	vulns := make(map[arena.NodeID]arena.Vulnerability, len(catalog))
	for _, v := range catalog {
		vulns[v.Node] = v.Slim()
	}

	return nodes, vulns
}

// StartingActors returns the default starting crew for a Localhost Manor night:
// a Red wraith on the porch (entering from outside) and a Blue hunter holding
// the server room. The slice is sorted by agent ID for determinism and is
// freshly built per call.
func StartingActors() []arena.Actor {
	actors := []arena.Actor{
		{ID: AgentRedWraith, Team: arena.TeamRed, Pos: NodePorch},
		{ID: AgentBlueHunter, Team: arena.TeamBlue, Pos: NodeServerRoom},
	}
	sort.Slice(actors, func(i, j int) bool { return actors[i].ID < actors[j].ID })
	return actors
}

// NewWorld builds a complete Localhost Manor arena.World for the given seed from
// the static map, the default starting crew and the vulnerability catalog. Its
// signature is exactly replay.WorldFactory, so it can be wired directly as the
// factory that rebuilds a night's initial World during replay.
func NewWorld(seed int64) (*arena.World, error) {
	nodes, vulns := Map()
	w, err := arena.NewWorld(seed, nodes, StartingActors(), vulns)
	if err != nil {
		return nil, fmt.Errorf("manor: build world: %w", err)
	}
	return w, nil
}
