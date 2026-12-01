package arena

import "testing"

// TestSnapshotHashDeterministic confirms that two Worlds built from the same
// seed and driven through the same moves produce byte-identical Snapshot
// hashes, and that re-hashing the same Snapshot is stable. This is the core
// guarantee replay relies on (Req 4.4 / P1 determinism).
func TestSnapshotHashDeterministic(t *testing.T) {
	moves := []Move{
		{Actor: "blue-1", Type: MoveLook},
		{Actor: "red-1", Type: MoveMove, Target: "hall"},
		{Actor: "red-1", Type: MoveAct, Kind: ActBreach, Target: "annex"},
		{Actor: "blue-1", Type: MoveAct, Kind: ActTrap},
	}

	run := func() [32]byte {
		w := buildFixture(t, 42)
		for _, m := range moves {
			_, _ = w.Apply(m)
		}
		return w.Snapshot().Hash()
	}

	a, b := run(), run()
	if a != b {
		t.Fatalf("Snapshot hashes differ across identical runs: %x != %x", a, b)
	}

	// Hashing the same snapshot twice is stable.
	w := buildFixture(t, 42)
	s := w.Snapshot()
	if s.Hash() != s.Hash() {
		t.Error("Snapshot.Hash() is not stable across calls")
	}
}

// TestSnapshotHashSensitive confirms that any observable change in state —
// moving an actor, breaching a node, revealing fog, setting a trap — changes
// the hash. If the hash were insensitive to these, replay could not detect a
// divergent reconstruction.
func TestSnapshotHashSensitive(t *testing.T) {
	base := buildFixture(t, 42).Snapshot().Hash()

	cases := []struct {
		name  string
		moves []Move
	}{
		{"actor moved", []Move{{Actor: "red-1", Type: MoveMove, Target: "hall"}}},
		{"node breached", []Move{
			{Actor: "red-1", Type: MoveMove, Target: "hall"},
			{Actor: "red-1", Type: MoveMove, Target: "annex"},
			{Actor: "red-1", Type: MoveAct, Kind: ActBreach, Target: "annex"},
		}},
		{"fog revealed", []Move{{Actor: "blue-1", Type: MoveLook}}},
		{"trap set", []Move{{Actor: "blue-1", Type: MoveAct, Kind: ActTrap}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := buildFixture(t, 42)
			for _, m := range tc.moves {
				_, _ = w.Apply(m)
			}
			got := w.Snapshot().Hash()
			if got == base {
				t.Errorf("%s: hash unchanged from base, want different", tc.name)
			}
		})
	}
}
