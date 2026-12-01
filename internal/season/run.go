package season

// run.go provides the one-call convenience entry points the CLI uses so the
// cmd package stays thin: it opens the stores, loads the night catalog, builds a
// Runner on the offline mock provider, runs a season and closes the stores.
//
// Two entry points mirror the two run-nights modes:
//
//   - RunDemo       the Req 10.3 demo: seven nights, tuned arc, mock provider,
//     to a ledger file (or in-memory when the path is empty).
//   - RunSeason     a general run of n nights from a base seed, unshaped.
//
// Both run entirely offline: the night policy and the morning coach both use the
// deterministic mock, so no credentials are needed (Req 10.1) and nothing opens
// a network port or executes agent output (Req 10.2) — the Arena is a pure
// simulation.

import (
	"fmt"

	"ward-and-wraith/internal/evolve"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/llm"
	"ward-and-wraith/internal/night"
)

// InMemoryLedger is the sentinel ledger path that keeps the ledger in memory
// (no file written). The Result reports "(in-memory)" as its LedgerPath.
const InMemoryLedger = ""

// memoryLabel is the LedgerPath label used for an in-memory run.
const memoryLabel = "(in-memory)"

// RunDemo runs the Req 10.3 demo: DemoNights nights with the tuned arc on the
// offline mock provider, recording to the ledger at ledgerPath. Pass
// InMemoryLedger ("") to keep the ledger in memory. The Elo store is always
// in-memory for the CLI demo (the trajectory is reported in the Result; the web
// serve command wires its own persistent Elo store). It returns the season
// Result.
func RunDemo(ledgerPath string) (Result, error) {
	return run(ledgerPath, Config{
		Nights:   DemoNights,
		BaseSeed: DefaultBaseSeed,
		Tuned:    true,
	})
}

// RunSeason runs a general season of n nights from baseSeed on the offline mock
// provider, recording to the ledger at ledgerPath (InMemoryLedger for memory).
// It does not apply the demo's tuned schedule — it is an honest run at the GM
// default turn limit — so it is the plumbing behind `wraith run-nights -n K
// -seed S`.
func RunSeason(ledgerPath string, n int, baseSeed int64) (Result, error) {
	return run(ledgerPath, Config{
		Nights:   n,
		BaseSeed: baseSeed,
	})
}

// run is the shared body: open the ledger (file or memory) and an in-memory Elo
// store, load the embedded night catalog, build a Runner on the mock provider,
// run the season and close the stores. The ledger is left on disk when a path
// was given so `wraith replay` can read it afterwards.
func run(ledgerPath string, cfg Config) (Result, error) {
	store, label, closeStore, err := openLedger(ledgerPath)
	if err != nil {
		return Result{}, err
	}
	defer closeStore()

	elo, err := evolve.OpenEloMemory()
	if err != nil {
		return Result{}, fmt.Errorf("season: open elo: %w", err)
	}
	defer func() { _ = elo.Close() }()

	themes, err := night.Load()
	if err != nil {
		return Result{}, fmt.Errorf("season: load night themes: %w", err)
	}

	r, err := New(store, elo, themes, llm.NewMock(), label)
	if err != nil {
		return Result{}, err
	}
	return r.Run(cfg)
}

// openLedger opens the ledger at path, or an in-memory ledger when path is
// empty. It returns the store, the label to report as the LedgerPath, and a
// close function the caller defers.
func openLedger(path string) (store *ledger.Store, label string, closeFn func(), err error) {
	if path == InMemoryLedger {
		s, e := ledger.OpenMemory()
		if e != nil {
			return nil, "", func() {}, fmt.Errorf("season: open in-memory ledger: %w", e)
		}
		return s, memoryLabel, func() { _ = s.Close() }, nil
	}
	s, e := ledger.Open(path)
	if e != nil {
		return nil, "", func() {}, fmt.Errorf("season: open ledger %q: %w", path, e)
	}
	return s, path, func() { _ = s.Close() }, nil
}
