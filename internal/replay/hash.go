package replay

import (
	"encoding/hex"

	"ward-and-wraith/internal/arena"
)

// hashHex renders a 32-byte digest as a lowercase hex string.
func hashHex(h [32]byte) string {
	return hex.EncodeToString(h[:])
}

// StateHash returns the hex-encoded canonical hash of a World's current
// Snapshot. Recorders (the GM) call this when writing the night's closing event
// so the ledger carries exactly the hash replay will later recompute. Keeping
// one function for both sides guarantees the recorded and recomputed hashes use
// the identical encoding.
func StateHash(w *arena.World) string {
	return hashHex(w.Snapshot().Hash())
}

// SnapshotHash returns the hex-encoded canonical hash of an already-taken
// Snapshot. It is the Snapshot-level companion to StateHash.
func SnapshotHash(s arena.Snapshot) string {
	return hashHex(s.Hash())
}
