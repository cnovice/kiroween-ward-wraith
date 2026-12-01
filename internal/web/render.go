package web

import (
	"sort"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/manor"
)

// RenderState is the data-driven description of the manor the canvas draws. It
// is the single payload the server renders into the page (and that task 13.2's
// SSE stream will re-push): everything the vanilla-JS canvas needs to paint the
// floor plan, fog of war, Blue's flashlight, Red positions and breaches without
// any further round-trips. It is a pure projection of an arena view/snapshot
// plus the static manor layout — no engine state leaks beyond what a spectator
// is allowed to see.
//
// The shape is deliberately flat and JSON-friendly: the canvas JS reads
// RenderState.Nodes/Edges/Actors directly. Fields are ordered deterministically
// (nodes by ID, edges by endpoints, actors by ID) so the same state always
// serializes identically — handy for golden tests and stable diffs.
type RenderState struct {
	// Night is the night number being shown (0 for a static/sample render).
	Night int `json:"night"`
	// Turn is the turn within the night (0 when not mid-night).
	Turn int `json:"turn"`
	// Theme is the night's theme label, shown in the header.
	Theme string `json:"theme"`
	// Perspective names whose fog this render respects: "blue", "red" or
	// "neutral". A Blue perspective hides unrevealed nodes behind fog; a neutral
	// perspective (the spectator default) reveals the whole house but still
	// marks which rooms Blue has lit with its flashlight.
	Perspective string `json:"perspective"`
	// Nodes are every room the viewer may see, ordered by ID.
	Nodes []RenderNode `json:"nodes"`
	// Edges are the corridors between visible rooms, ordered and de-duplicated.
	Edges []RenderEdge `json:"edges"`
	// Actors are the crew members visible to the viewer, ordered by ID.
	Actors []RenderActor `json:"actors"`
	// Legend describes the marker/colour vocabulary so the canvas can draw a key.
	Legend []LegendItem `json:"legend"`
}

// RenderNode is one room as the canvas should draw it. The booleans are the
// four visual states Requirement 8.1 calls for, pre-computed server-side so the
// canvas is a dumb painter.
type RenderNode struct {
	// ID is the stable node identifier (e.g. "cellar.vault").
	ID string `json:"id"`
	// Name is the themed, human room name (e.g. "The Vault").
	Name string `json:"name"`
	// Floor is the manor storey this room sits on: "cellar", "ground",
	// "floor1" or "floor2". The canvas lays rooms out in floor bands.
	Floor string `json:"floor"`
	// Col is a stable 0-based column index within the floor, so the canvas can
	// place rooms left-to-right without hard-coding coordinates.
	Col int `json:"col"`
	// Revealed is true when the room is lit by Blue's flashlight (Blue has
	// explored it). The canvas draws revealed rooms bright and fogged rooms dark.
	Revealed bool `json:"revealed"`
	// Fogged is true when the room is hidden by fog of war for the current
	// perspective. On a Blue perspective a fogged room is omitted entirely; on a
	// neutral/spectator perspective it is shown but drawn darkened, so the
	// audience can see the shape of the unexplored house.
	Fogged bool `json:"fogged"`
	// Breached is true once Red has broken into the room. Drawn in blood-red.
	Breached bool `json:"breached"`
	// IsVault marks Red's exfiltration target, drawn as the pulsing crimson vault.
	IsVault bool `json:"isVault"`
	// HasVuln is true when a weakness is sited here, drawn with the pumpkin glow.
	HasVuln bool `json:"hasVuln"`
	// VulnLabel is the themed weakness label (e.g. "the secret passage"); empty
	// when the viewer should not know of a weakness here.
	VulnLabel string `json:"vulnLabel,omitempty"`
	// VulnReal is the real-security meaning paired with the themed label, so the
	// UI can reveal "what it really means" on demand (steering: themed and real
	// travel together).
	VulnReal string `json:"vulnReal,omitempty"`
	// Trapped is true when Blue has set a trap here (only ever set on a
	// Blue/neutral perspective; Red never sees traps).
	Trapped bool `json:"trapped,omitempty"`
}

// RenderEdge is one corridor between two rooms, as an ordered pair of node IDs.
type RenderEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// RenderActor is one crew member the viewer can see, placed on a node.
type RenderActor struct {
	// ID is the agent identifier.
	ID string `json:"id"`
	// Team is "red", "blue" or "neutral"; the canvas picks the 💀/👻 marker and
	// colour from this.
	Team string `json:"team"`
	// Pos is the node the actor stands on.
	Pos string `json:"pos"`
	// Marker is the emoji glyph the canvas draws for this actor.
	Marker string `json:"marker"`
}

// LegendItem is one entry in the map key.
type LegendItem struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// floorOf maps a node ID to its manor storey. Node IDs are namespaced by floor
// (cellar.*, ground.*, floor1.*, floor2.*), so the prefix is the storey.
func floorOf(id arena.NodeID) string {
	s := string(id)
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			return s[:i]
		}
	}
	return "ground"
}

// FloorOrder is the top-to-bottom storey order the canvas lays out (cellar at
// the top like the demo, then ground, first, second). Exported so the template
// can render floor bands in the same order the data uses.
var FloorOrder = []string{"cellar", "ground", "floor1", "floor2"}

// themedVuln indexes the manor catalog by node so a render can pair a weakness
// with its themed label and real-security meaning. Built once; read-only.
var themedVuln = func() map[arena.NodeID]manor.Vuln {
	m := make(map[arena.NodeID]manor.Vuln)
	for _, v := range manor.Catalog() {
		m[v.Node] = v
	}
	return m
}()

// RenderFromView projects a fog-filtered arena.View into the canvas RenderState.
// It is the Blue/Red perspective path: the view has already dropped fogged nodes
// (for Blue) and concealed traps (for Red), so this function simply paints what
// the team is allowed to know. Revealed is true for every node present in a Blue
// view (a Blue node is in the view only because Blue lit it); for other teams a
// present node counts as revealed to the audience.
//
// meta carries the night/turn/theme header context; pass the zero RenderMeta for
// a context-free render.
func RenderFromView(v arena.View, meta RenderMeta) RenderState {
	rs := RenderState{
		Night:       meta.Night,
		Turn:        meta.Turn,
		Theme:       meta.Theme,
		Perspective: string(v.Team),
	}

	present := make(map[arena.NodeID]bool, len(v.Nodes))
	for _, n := range v.Nodes {
		present[n.ID] = true
	}

	cols := map[string]int{}
	for _, n := range v.Nodes {
		floor := floorOf(n.ID)
		rn := RenderNode{
			ID:       string(n.ID),
			Name:     n.Name,
			Floor:    floor,
			Col:      cols[floor],
			Revealed: true, // a node present in a fog-filtered view is known.
			Fogged:   false,
			Breached: n.Breached,
			IsVault:  n.IsVault,
			HasVuln:  n.HasVuln,
			Trapped:  n.Trapped,
		}
		cols[floor]++
		if n.HasVuln {
			if cat, ok := themedVuln[n.ID]; ok {
				rn.VulnLabel = cat.ThemedLabel
				rn.VulnReal = cat.RealMeaning
			}
		}
		rs.Nodes = append(rs.Nodes, rn)
	}

	rs.Edges = edgesAmong(present, func(id arena.NodeID) []arena.NodeID {
		for _, n := range v.Nodes {
			if n.ID == id {
				return n.Neighbors
			}
		}
		return nil
	})

	for _, a := range v.Actors {
		rs.Actors = append(rs.Actors, RenderActor{
			ID:     string(a.ID),
			Team:   string(a.Team),
			Pos:    string(a.Pos),
			Marker: markerFor(a.Team),
		})
	}

	rs.Legend = defaultLegend()
	normalize(&rs)
	return rs
}

// RenderFromSnapshot projects the full, unfiltered world Snapshot into a
// spectator (neutral) RenderState. This is the broadcast view used by the web
// UI: the whole house is laid out so the audience sees its shape, every room
// Blue has lit (RevealedByBlue) glows with the flashlight, un-lit rooms are
// shown but drawn fogged/darkened, breached rooms are blood-red and Red actors
// are always visible (a spectator is not fog-limited). Traps are shown because
// the spectator view is not Red.
func RenderFromSnapshot(s arena.Snapshot, meta RenderMeta) RenderState {
	rs := RenderState{
		Night:       meta.Night,
		Turn:        meta.Turn,
		Theme:       meta.Theme,
		Perspective: "neutral",
	}

	present := make(map[arena.NodeID]bool, len(s.Nodes))
	neighbors := make(map[arena.NodeID][]arena.NodeID, len(s.Nodes))
	for _, n := range s.Nodes {
		present[n.ID] = true
		neighbors[n.ID] = n.Neighbors
	}

	cols := map[string]int{}
	for _, n := range s.Nodes {
		floor := floorOf(n.ID)
		rn := RenderNode{
			ID:       string(n.ID),
			Name:     n.Name,
			Floor:    floor,
			Col:      cols[floor],
			Revealed: n.RevealedByBlue, // flashlight: lit only where Blue explored.
			Fogged:   !n.RevealedByBlue,
			Breached: n.Breached,
			IsVault:  n.IsVault,
			HasVuln:  n.VulnID != "",
			Trapped:  n.Trapped,
		}
		cols[floor]++
		if n.VulnID != "" {
			if cat, ok := themedVuln[n.ID]; ok {
				rn.VulnLabel = cat.ThemedLabel
				rn.VulnReal = cat.RealMeaning
			}
		}
		rs.Nodes = append(rs.Nodes, rn)
	}

	rs.Edges = edgesAmong(present, func(id arena.NodeID) []arena.NodeID { return neighbors[id] })

	for _, a := range s.Actors {
		rs.Actors = append(rs.Actors, RenderActor{
			ID:     string(a.ID),
			Team:   string(a.Team),
			Pos:    string(a.Pos),
			Marker: markerFor(a.Team),
		})
	}

	rs.Legend = defaultLegend()
	normalize(&rs)
	return rs
}

// RenderMeta carries the night/turn/theme header context for a render. It is
// separate from the view/snapshot because that context lives with the GM, not
// the Arena.
type RenderMeta struct {
	Night int
	Turn  int
	Theme string
}

// edgesAmong builds the de-duplicated, ordered corridor list among the set of
// present nodes. An edge is kept only when both endpoints are present (so a Blue
// fog view does not draw corridors into rooms it cannot see), and each
// undirected corridor is emitted once as a sorted (From<=To) pair. The result is
// sorted by normalize, so the map iteration here never affects output order.
func edgesAmong(present map[arena.NodeID]bool, neighborsOf func(arena.NodeID) []arena.NodeID) []RenderEdge {
	seen := map[[2]string]bool{}
	var edges []RenderEdge
	for id := range present {
		for _, nb := range neighborsOf(id) {
			if !present[nb] {
				continue
			}
			a, b := string(id), string(nb)
			if a > b {
				a, b = b, a
			}
			key := [2]string{a, b}
			if seen[key] {
				continue
			}
			seen[key] = true
			edges = append(edges, RenderEdge{From: a, To: b})
		}
	}
	return edges
}

// markerFor returns the emoji glyph the canvas draws for an actor of a team.
func markerFor(team arena.Team) string {
	switch team {
	case arena.TeamRed:
		return "💀"
	case arena.TeamBlue:
		return "👻"
	default:
		return "🕯️"
	}
}

// defaultLegend returns the static map key matching the canvas vocabulary.
func defaultLegend() []LegendItem {
	return []LegendItem{
		{Key: "revealed", Label: "Explored (flashlight)"},
		{Key: "fog", Label: "Fog of war"},
		{Key: "breached", Label: "Breached"},
		{Key: "vuln", Label: "Vulnerability"},
		{Key: "vault", Label: "Target vault"},
		{Key: "red", Label: "Red wraith"},
		{Key: "blue", Label: "Blue hunter"},
	}
}

// normalize sorts every slice into its canonical deterministic order so the
// RenderState serializes identically for equal inputs: nodes by ID, edges by
// (From,To), actors by ID. Column indices were assigned in node-ID order during
// projection (the view/snapshot slices are already ID-ordered), which matches
// this final sort.
func normalize(rs *RenderState) {
	sort.Slice(rs.Nodes, func(i, j int) bool { return rs.Nodes[i].ID < rs.Nodes[j].ID })
	sort.Slice(rs.Edges, func(i, j int) bool {
		if rs.Edges[i].From != rs.Edges[j].From {
			return rs.Edges[i].From < rs.Edges[j].From
		}
		return rs.Edges[i].To < rs.Edges[j].To
	})
	sort.Slice(rs.Actors, func(i, j int) bool { return rs.Actors[i].ID < rs.Actors[j].ID })
}
