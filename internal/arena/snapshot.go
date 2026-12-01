package arena

import (
	"crypto/sha256"
	"encoding/binary"
)

// Snapshot is a deterministic, comparable copy of the full World state. It is
// the canonical way to compare two Worlds for equality (e.g. to assert that the
// same seed and move list produced identical state) without exposing the
// World's internal maps. Fields are ordered slices so two Snapshots from
// equivalent runs are deeply equal regardless of how the Worlds were built.
type Snapshot struct {
	Seed   int64
	Nodes  []NodeState
	Actors []ActorState
}

// NodeState is the observable state of one node in a Snapshot.
type NodeState struct {
	ID             NodeID
	Name           string
	Neighbors      []NodeID
	IsVault        bool
	RevealedByBlue bool
	Breached       bool
	Trapped        bool
	VulnID         string
	VulnClass      string
	VulnExploited  bool
}

// ActorState is the observable state of one actor in a Snapshot.
type ActorState struct {
	ID   AgentID
	Team Team
	Pos  NodeID
}

// Snapshot returns a deterministic copy of the current World state. Nodes are
// ordered by NodeID and actors by AgentID (both walk sorted ID slices, never
// the backing maps), so Snapshots of two equivalent runs are deeply equal.
func (w *World) Snapshot() Snapshot {
	s := Snapshot{
		Seed:   w.seed,
		Nodes:  make([]NodeState, 0, len(w.nodeOrder)),
		Actors: make([]ActorState, 0, len(w.actorOrder)),
	}
	for _, id := range w.nodeOrder {
		n := w.nodes[id]
		ns := NodeState{
			ID:             n.ID,
			Name:           n.Name,
			Neighbors:      append([]NodeID(nil), n.Neighbors...),
			IsVault:        n.IsVault,
			RevealedByBlue: n.RevealedByBlue,
			Breached:       n.Breached,
			Trapped:        n.Trapped,
		}
		if n.Vuln != nil {
			ns.VulnID = n.Vuln.ID
			ns.VulnClass = n.Vuln.Class
			ns.VulnExploited = n.Vuln.Exploited
		}
		s.Nodes = append(s.Nodes, ns)
	}
	for _, id := range w.actorOrder {
		a := w.actors[id]
		s.Actors = append(s.Actors, ActorState{ID: a.ID, Team: a.Team, Pos: a.Pos})
	}
	return s
}

// Hash returns a deterministic SHA-256 digest over the full Snapshot. Two
// Snapshots that are deeply equal always produce the same digest, and any
// difference in node or actor state produces a different digest. This is the
// canonical "final Arena state hash" compared during replay (Req 4.4).
//
// The encoding is length-prefixed and walks the Snapshot's already-sorted Nodes
// and Actors slices, so it depends only on state, never on Go's map-iteration
// order or the wall clock. Because every variable-length field is written with
// an explicit length prefix, no two distinct Snapshots can encode to the same
// byte stream.
func (s Snapshot) Hash() [32]byte {
	h := sha256.New()
	var num [8]byte

	writeUint := func(v uint64) {
		binary.BigEndian.PutUint64(num[:], v)
		h.Write(num[:])
	}
	writeBytes := func(b []byte) {
		writeUint(uint64(len(b)))
		h.Write(b)
	}
	writeStr := func(str string) { writeBytes([]byte(str)) }
	writeBool := func(b bool) {
		if b {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
	}

	writeUint(uint64(s.Seed))

	writeUint(uint64(len(s.Nodes)))
	for _, n := range s.Nodes {
		writeStr(string(n.ID))
		writeStr(n.Name)
		writeUint(uint64(len(n.Neighbors)))
		for _, nb := range n.Neighbors {
			writeStr(string(nb))
		}
		writeBool(n.IsVault)
		writeBool(n.RevealedByBlue)
		writeBool(n.Breached)
		writeBool(n.Trapped)
		writeStr(n.VulnID)
		writeStr(n.VulnClass)
		writeBool(n.VulnExploited)
	}

	writeUint(uint64(len(s.Actors)))
	for _, a := range s.Actors {
		writeStr(string(a.ID))
		writeStr(string(a.Team))
		writeStr(string(a.Pos))
	}

	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}
