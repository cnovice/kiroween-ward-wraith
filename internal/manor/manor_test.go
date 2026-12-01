package manor

import (
	"testing"

	"ward-and-wraith/internal/arena"
)

// requiredVulns names the eight vulnerabilities Requirement 1.2 mandates, each
// paired with the node it must be sited on in this map.
var requiredVulns = map[string]arena.NodeID{
	VulnExposedAdminPort:  NodeWindow,
	VulnHardcodedKey:      NodeArchive,
	VulnUnauthInternalAPI: NodeServantsQuarters,
	VulnAbandonedLegacy:   NodeAnnex,
	VulnDebugEndpoint:     NodeSecretPassage,
	VulnSecretsInChat:     NodeMeetingRoom,
	VulnUnpatchedLibrary:  NodeMasterBedroom,
	VulnVaultCustomerData: NodeVault,
}

// TestMapHasFourteenNamedRooms checks the manor is the ~14-node house the design
// calls for and that every room has a non-empty themed name (Requirement 1.1).
func TestMapHasFourteenNamedRooms(t *testing.T) {
	nodes, _ := Map()
	if got := len(nodes); got != 14 {
		t.Fatalf("expected 14 rooms, got %d", got)
	}
	for _, n := range nodes {
		if n.ID == "" {
			t.Errorf("node with empty ID: %+v", n)
		}
		if n.Name == "" {
			t.Errorf("node %q has an empty themed name", n.ID)
		}
	}
}

// TestMapNodesSortedByID guarantees deterministic ordering of the returned node
// slice regardless of Go's map-iteration order.
func TestMapNodesSortedByID(t *testing.T) {
	nodes, _ := Map()
	for i := 1; i < len(nodes); i++ {
		if nodes[i-1].ID >= nodes[i].ID {
			t.Fatalf("nodes not strictly sorted by ID: %q then %q", nodes[i-1].ID, nodes[i].ID)
		}
	}
}

// TestAdjacencyReferencesExistingNodes verifies every neighbour points at a real
// node and that no node lists itself (internal consistency, Requirement 1.1).
func TestAdjacencyReferencesExistingNodes(t *testing.T) {
	nodes, _ := Map()
	exists := make(map[arena.NodeID]bool, len(nodes))
	for _, n := range nodes {
		exists[n.ID] = true
	}
	for _, n := range nodes {
		for _, nb := range n.Neighbors {
			if !exists[nb] {
				t.Errorf("node %q references missing neighbour %q", n.ID, nb)
			}
			if nb == n.ID {
				t.Errorf("node %q lists itself as a neighbour", n.ID)
			}
		}
	}
}

// TestAdjacencyIsSymmetric verifies corridors are two-way: if A lists B, B lists
// A. The engine resolves movement against neighbours, so asymmetry would create
// one-way corridors the design does not intend.
func TestAdjacencyIsSymmetric(t *testing.T) {
	nodes, _ := Map()
	neighbors := make(map[arena.NodeID]map[arena.NodeID]bool, len(nodes))
	for _, n := range nodes {
		set := make(map[arena.NodeID]bool, len(n.Neighbors))
		for _, nb := range n.Neighbors {
			set[nb] = true
		}
		neighbors[n.ID] = set
	}
	for id, set := range neighbors {
		for nb := range set {
			if !neighbors[nb][id] {
				t.Errorf("corridor %q->%q is not mirrored by %q->%q", id, nb, nb, id)
			}
		}
	}
}

// TestNeighborsSorted ensures each neighbour list is sorted (determinism).
func TestNeighborsSorted(t *testing.T) {
	nodes, _ := Map()
	for _, n := range nodes {
		for i := 1; i < len(n.Neighbors); i++ {
			if n.Neighbors[i-1] >= n.Neighbors[i] {
				t.Errorf("node %q neighbours not strictly sorted: %q then %q",
					n.ID, n.Neighbors[i-1], n.Neighbors[i])
			}
		}
	}
}

// TestExactlyOneVault asserts a single node is flagged as the vault (Red's win
// condition). More than one, or none, would break win resolution.
func TestExactlyOneVault(t *testing.T) {
	nodes, _ := Map()
	var count int
	var vaultID arena.NodeID
	for _, n := range nodes {
		if n.IsVault {
			count++
			vaultID = n.ID
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly one vault node, got %d", count)
	}
	if vaultID != NodeVault {
		t.Errorf("vault flagged on %q, expected %q", vaultID, NodeVault)
	}
}

// TestAllRequiredVulnerabilitiesPresent checks Requirement 1.2: all eight named
// vulnerabilities exist, each sited on an existing node, each with a non-empty
// themed label and real meaning that travel together.
func TestAllRequiredVulnerabilitiesPresent(t *testing.T) {
	nodes, _ := Map()
	exists := make(map[arena.NodeID]bool, len(nodes))
	for _, n := range nodes {
		exists[n.ID] = true
	}

	byID := make(map[string]Vuln)
	for _, v := range Catalog() {
		byID[v.ID] = v
	}

	for id, wantNode := range requiredVulns {
		v, ok := byID[id]
		if !ok {
			t.Errorf("required vulnerability %q missing from catalog", id)
			continue
		}
		if v.Node != wantNode {
			t.Errorf("vulnerability %q sited on %q, expected %q", id, v.Node, wantNode)
		}
		if !exists[v.Node] {
			t.Errorf("vulnerability %q sited on non-existent node %q", id, v.Node)
		}
		if v.ThemedLabel == "" {
			t.Errorf("vulnerability %q has an empty themed label", id)
		}
		if v.RealMeaning == "" {
			t.Errorf("vulnerability %q has an empty real meaning", id)
		}
	}
}

// TestCatalogEntriesWellFormed checks every catalog entry (not just the required
// eight) carries both labels and an exploit move, so no half-defined weakness
// slips in later.
func TestCatalogEntriesWellFormed(t *testing.T) {
	for _, v := range Catalog() {
		if v.ID == "" {
			t.Errorf("catalog entry with empty ID: %+v", v)
		}
		if v.ThemedLabel == "" {
			t.Errorf("vulnerability %q has an empty themed label", v.ID)
		}
		if v.RealMeaning == "" {
			t.Errorf("vulnerability %q has an empty real meaning", v.ID)
		}
		if v.Class == "" {
			t.Errorf("vulnerability %q has an empty class", v.ID)
		}
		if v.ExploitMove == arena.ActNone {
			t.Errorf("vulnerability %q has no exploit move", v.ID)
		}
	}
}

// TestSlimVulnsSitedOnNodes checks the slim vuln map returned by Map covers
// exactly the catalog, keyed by the right node.
func TestSlimVulnsSitedOnNodes(t *testing.T) {
	nodes, vulns := Map()
	nodeByID := make(map[arena.NodeID]arena.Node, len(nodes))
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}
	if len(vulns) != len(catalog) {
		t.Fatalf("expected %d sited vulnerabilities, got %d", len(catalog), len(vulns))
	}
	for node, v := range vulns {
		if _, ok := nodeByID[node]; !ok {
			t.Errorf("vulnerability %q sited on missing node %q", v.ID, node)
		}
		if v.Exploited {
			t.Errorf("vulnerability %q should start unexploited", v.ID)
		}
	}
}

// TestStartingActorsValid checks the default crew is one Red and one Blue placed
// on existing nodes, Red at the porch (outside-in) and Blue inside the house.
func TestStartingActorsValid(t *testing.T) {
	nodes, _ := Map()
	exists := make(map[arena.NodeID]bool, len(nodes))
	for _, n := range nodes {
		exists[n.ID] = true
	}

	actors := StartingActors()
	if len(actors) != 2 {
		t.Fatalf("expected 2 starting actors, got %d", len(actors))
	}

	teams := make(map[arena.Team]arena.NodeID)
	for _, a := range actors {
		if !exists[a.Pos] {
			t.Errorf("actor %q placed on missing node %q", a.ID, a.Pos)
		}
		teams[a.Team] = a.Pos
	}
	if teams[arena.TeamRed] != NodePorch {
		t.Errorf("expected Red to start at the porch, got %q", teams[arena.TeamRed])
	}
	if teams[arena.TeamBlue] != NodeServerRoom {
		t.Errorf("expected Blue to start in the server room, got %q", teams[arena.TeamBlue])
	}
}

// TestNewWorldBuildsValidWorld checks NewWorld constructs an arena.World with no
// error and that the resulting snapshot reflects the map (vault present, all
// vulnerabilities sited).
func TestNewWorldBuildsValidWorld(t *testing.T) {
	w, err := NewWorld(42)
	if err != nil {
		t.Fatalf("NewWorld returned error: %v", err)
	}
	if w == nil {
		t.Fatal("NewWorld returned a nil world")
	}

	snap := w.Snapshot()
	if len(snap.Nodes) != 14 {
		t.Errorf("world has %d nodes, expected 14", len(snap.Nodes))
	}

	var vaults, vulnCount int
	for _, n := range snap.Nodes {
		if n.IsVault {
			vaults++
		}
		if n.VulnID != "" {
			vulnCount++
		}
	}
	if vaults != 1 {
		t.Errorf("world has %d vault nodes, expected 1", vaults)
	}
	if vulnCount != len(catalog) {
		t.Errorf("world has %d sited vulnerabilities, expected %d", vulnCount, len(catalog))
	}
}

// TestNewWorldDeterministic checks Requirement 1.3 at the map level: the same
// seed produces an identical initial Snapshot hash.
func TestNewWorldDeterministic(t *testing.T) {
	w1, err := NewWorld(7)
	if err != nil {
		t.Fatalf("first NewWorld: %v", err)
	}
	w2, err := NewWorld(7)
	if err != nil {
		t.Fatalf("second NewWorld: %v", err)
	}
	if w1.Snapshot().Hash() != w2.Snapshot().Hash() {
		t.Error("same seed produced different initial world hashes")
	}
}

// TestVaultReachableFromPorch confirms the manor is connected enough for Red to
// reach the vault from its entry point — otherwise the win condition would be
// unreachable. A simple breadth-first walk over the adjacency suffices.
func TestVaultReachableFromPorch(t *testing.T) {
	nodes, _ := Map()
	adj := make(map[arena.NodeID][]arena.NodeID, len(nodes))
	for _, n := range nodes {
		adj[n.ID] = n.Neighbors
	}

	seen := map[arena.NodeID]bool{NodePorch: true}
	queue := []arena.NodeID{NodePorch}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nb := range adj[cur] {
			if !seen[nb] {
				seen[nb] = true
				queue = append(queue, nb)
			}
		}
	}
	if !seen[NodeVault] {
		t.Error("vault is not reachable from the porch; Red could never win")
	}
	// Every node should be reachable — no orphan rooms.
	if len(seen) != len(nodes) {
		t.Errorf("only %d of %d nodes reachable from the porch", len(seen), len(nodes))
	}
}
