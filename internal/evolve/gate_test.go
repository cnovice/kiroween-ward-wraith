package evolve

import (
	"encoding/json"
	"testing"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
)

// --- test fixtures -----------------------------------------------------------

// scriptedRunner is a deterministic MatchRunner for gate tests: it maps each
// gated-team version to a fixed gm.Result, so a test can make the candidate
// strictly out-perform (or under-perform) each opponent and thereby control the
// win/lose majority precisely. It is a pure function of version (seed is
// ignored), which keeps the gate's own determinism the thing under test.
func scriptedRunner(byVersion map[int]gm.Result) MatchRunner {
	return func(_ arena.Team, version int, _ int64, _ GateConfig) (gm.Result, error) {
		return byVersion[version], nil
	}
}

// newEloAndLedger opens fresh in-memory stores for a gate test and registers
// their cleanup.
func newEloAndLedger(t *testing.T) (*EloStore, *ledger.Store) {
	t.Helper()
	elo, err := OpenEloMemory()
	if err != nil {
		t.Fatalf("open elo: %v", err)
	}
	t.Cleanup(func() { _ = elo.Close() })
	lg, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = lg.Close() })
	return elo, lg
}

// countKind returns how many events of a given kind the ledger holds.
func countKind(t *testing.T, lg *ledger.Store, kind ledger.EventKind) int {
	t.Helper()
	all, err := lg.All()
	if err != nil {
		t.Fatalf("ledger all: %v", err)
	}
	n := 0
	for _, e := range all {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// --- promotion: majority win -------------------------------------------------

// TestGatePromotesOnMajorityWin exercises the promote branch: a Red candidate
// that breaches the vault faster than every opponent wins every match, so it
// takes a strict majority and is promoted. A single KindPromoted event must be
// appended carrying the right from/to versions and match tally (Req 6.3, 6.4).
func TestGatePromotesOnMajorityWin(t *testing.T) {
	elo, lg := newEloAndLedger(t)

	candidate := TeamVersion{Team: arena.TeamRed, Version: 4}
	current := TeamVersion{Team: arena.TeamRed, Version: 3}
	hof := []TeamVersion{
		{Team: arena.TeamRed, Version: 1},
		{Team: arena.TeamRed, Version: 2},
	}

	// Candidate breaches in 5 turns; every opponent breaches slower (10 turns),
	// so the candidate strictly out-performs each opponent on every match.
	run := scriptedRunner(map[int]gm.Result{
		4: {Winner: gm.WinnerRed, VaultBreached: true, Turns: 5},
		3: {Winner: gm.WinnerRed, VaultBreached: true, Turns: 10},
		2: {Winner: gm.WinnerRed, VaultBreached: true, Turns: 10},
		1: {Winner: gm.WinnerRed, VaultBreached: true, Turns: 10},
	})

	res, err := Gate(candidate, current, elo, lg, run, GateConfig{Matches: 3, HallOfFame: hof, BaseSeed: 100})
	if err != nil {
		t.Fatalf("gate: %v", err)
	}

	// 3 opponents (current + 2 HoF) * 3 matches = 9 matches, all won.
	if res.MatchesTotal != 9 {
		t.Fatalf("MatchesTotal = %d, want 9", res.MatchesTotal)
	}
	if res.MatchesWon != 9 {
		t.Fatalf("MatchesWon = %d, want 9", res.MatchesWon)
	}
	if !res.Promoted {
		t.Fatalf("Promoted = false, want true on a 9/9 sweep")
	}
	if res.PromotionSeq == 0 {
		t.Fatalf("PromotionSeq = 0, want the appended event's seq")
	}

	// Exactly one promotion event, with the right body.
	if got := countKind(t, lg, ledger.KindPromoted); got != 1 {
		t.Fatalf("KindPromoted count = %d, want 1", got)
	}
	ev, err := lg.Get(res.PromotionSeq)
	if err != nil {
		t.Fatalf("get promotion event: %v", err)
	}
	if ev.Kind != ledger.KindPromoted {
		t.Fatalf("event kind = %q, want promoted", ev.Kind)
	}
	if ev.Actor != "gm" {
		t.Errorf("event actor = %q, want gm", ev.Actor)
	}
	if ev.Evidence != ledger.EvidenceMeasured {
		t.Errorf("event evidence = %q, want measured", ev.Evidence)
	}
	var body promotedBody
	if err := json.Unmarshal(ev.Body, &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body.Team != arena.TeamRed || body.FromVersion != 3 || body.ToVersion != 4 {
		t.Errorf("body team/from/to = %s/%d/%d, want red/3/4", body.Team, body.FromVersion, body.ToVersion)
	}
	if body.MatchesWon != 9 || body.MatchesTotal != 9 {
		t.Errorf("body tally = %d/%d, want 9/9", body.MatchesWon, body.MatchesTotal)
	}
}

// --- promotion safety: no majority (P7) --------------------------------------

// TestGateNoPromotionOnMinorityKeepsCurrent exercises the no-promote branch and
// promotion safety (P7): a candidate that loses the majority of its matches is
// not promoted, no KindPromoted event is appended, and the current-version
// pointer the caller holds is unchanged (Req 6.3).
func TestGateNoPromotionOnMinorityKeepsCurrent(t *testing.T) {
	elo, lg := newEloAndLedger(t)

	candidate := TeamVersion{Team: arena.TeamBlue, Version: 2}
	current := TeamVersion{Team: arena.TeamBlue, Version: 1}

	// Blue candidate always lets Red in (breached); current always holds the
	// line. For a Blue gated side, holding out-performs being breached, so the
	// candidate loses every match.
	run := scriptedRunner(map[int]gm.Result{
		2: {Winner: gm.WinnerRed, VaultBreached: true, Turns: 8},                  // candidate: breached
		1: {Winner: gm.WinnerBlue, VaultBreached: false, Turns: 12, Score: 7},     // current: held
	})

	res, err := Gate(candidate, current, elo, lg, run, GateConfig{Matches: 3, BaseSeed: 42})
	if err != nil {
		t.Fatalf("gate: %v", err)
	}

	if res.MatchesTotal != 3 {
		t.Fatalf("MatchesTotal = %d, want 3", res.MatchesTotal)
	}
	if res.MatchesWon != 0 {
		t.Fatalf("MatchesWon = %d, want 0", res.MatchesWon)
	}
	if res.Promoted {
		t.Fatalf("Promoted = true, want false on a 0/3 result (P7)")
	}
	if res.PromotionSeq != 0 {
		t.Errorf("PromotionSeq = %d, want 0 when not promoted", res.PromotionSeq)
	}

	// P7: no promotion event was written — the ledger holds nothing of that kind.
	if got := countKind(t, lg, ledger.KindPromoted); got != 0 {
		t.Fatalf("KindPromoted count = %d, want 0 when not promoted (P7)", got)
	}
	// The caller's current pointer is a value and was never handed to the gate
	// for mutation; it must still read v1.
	if current.Version != 1 {
		t.Fatalf("current version changed to %d, want unchanged at 1 (P7)", current.Version)
	}
}

// TestGateTieIsNotAMajority pins the strict-majority rule at the boundary: with
// an even match count split exactly in half, the candidate is NOT promoted (a
// tie leaves the incumbent in place).
func TestGateTieIsNotAMajority(t *testing.T) {
	elo, lg := newEloAndLedger(t)

	candidate := TeamVersion{Team: arena.TeamRed, Version: 3}
	current := TeamVersion{Team: arena.TeamRed, Version: 2}
	hof := []TeamVersion{{Team: arena.TeamRed, Version: 1}}

	// 2 opponents * 2 matches = 4 total. Candidate beats the current (breach vs
	// no-breach) but loses to the HoF v1 (breach but slower vs faster): 2 wins,
	// 2 losses — an exact tie, which is not a strict majority.
	run := func(_ arena.Team, version int, _ int64, _ GateConfig) (gm.Result, error) {
		switch version {
		case 3: // candidate: breaches in 9 (beats current, loses to v1's 3)
			return gm.Result{Winner: gm.WinnerRed, VaultBreached: true, Turns: 9}, nil
		case 2: // current: no breach — candidate beats it
			return gm.Result{Winner: gm.WinnerBlue, VaultBreached: false, Turns: 12}, nil
		case 1: // HoF v1: breaches faster than candidate — candidate loses
			return gm.Result{Winner: gm.WinnerRed, VaultBreached: true, Turns: 3}, nil
		}
		return gm.Result{}, nil
	}

	res, err := Gate(candidate, current, elo, lg, run, GateConfig{Matches: 2, HallOfFame: hof, BaseSeed: 1})
	if err != nil {
		t.Fatalf("gate: %v", err)
	}
	if res.MatchesTotal != 4 {
		t.Fatalf("MatchesTotal = %d, want 4", res.MatchesTotal)
	}
	if res.MatchesWon != 2 {
		t.Fatalf("MatchesWon = %d, want 2 (tie)", res.MatchesWon)
	}
	if res.Promoted {
		t.Fatalf("Promoted = true on a 2/4 tie, want false (strict majority required)")
	}
	if got := countKind(t, lg, ledger.KindPromoted); got != 0 {
		t.Fatalf("KindPromoted = %d on a tie, want 0", got)
	}
}

// --- Elo updated after every match (Req 6.5) ---------------------------------

// TestGateUpdatesEloEveryMatch asserts the EloStore grows by exactly two rows
// per match (one per participant), regardless of promotion outcome (Req 6.5).
func TestGateUpdatesEloEveryMatch(t *testing.T) {
	elo, lg := newEloAndLedger(t)

	candidate := TeamVersion{Team: arena.TeamRed, Version: 3}
	current := TeamVersion{Team: arena.TeamRed, Version: 2}
	hof := []TeamVersion{{Team: arena.TeamRed, Version: 1}}

	run := scriptedRunner(map[int]gm.Result{
		3: {Winner: gm.WinnerRed, VaultBreached: true, Turns: 5},
		2: {Winner: gm.WinnerRed, VaultBreached: true, Turns: 10},
		1: {Winner: gm.WinnerRed, VaultBreached: true, Turns: 10},
	})

	// 2 opponents * 4 matches = 8 matches.
	res, err := Gate(candidate, current, elo, lg, run, GateConfig{Matches: 4, HallOfFame: hof, BaseSeed: 9})
	if err != nil {
		t.Fatalf("gate: %v", err)
	}
	if res.MatchesTotal != 8 {
		t.Fatalf("MatchesTotal = %d, want 8", res.MatchesTotal)
	}

	rows, err := elo.Len()
	if err != nil {
		t.Fatalf("elo len: %v", err)
	}
	if want := 2 * res.MatchesTotal; rows != want {
		t.Fatalf("elo rows = %d, want %d (2 per match)", rows, want)
	}

	// The candidate, having won every match, must be rated above StartRating.
	rc, err := elo.Rating(candidate)
	if err != nil {
		t.Fatalf("rating candidate: %v", err)
	}
	if rc <= StartRating {
		t.Errorf("candidate rating = %v, want > %v after winning every match", rc, StartRating)
	}
}

// --- determinism -------------------------------------------------------------

// TestGateDeterministic asserts the same candidate/opponents/seeds produce the
// same GateResult and the same promotion decision on two independent runs, using
// the real manor-backed runner so the whole simulated pipeline is exercised.
func TestGateDeterministic(t *testing.T) {
	candidate := TeamVersion{Team: arena.TeamRed, Version: 2}
	current := TeamVersion{Team: arena.TeamRed, Version: 1}

	run := func() GateResult {
		elo, lg := newEloAndLedger(t)
		res, err := Gate(candidate, current, elo, lg, nil, GateConfig{Matches: 3, BaseSeed: 2024})
		if err != nil {
			t.Fatalf("gate: %v", err)
		}
		return res
	}

	a := run()
	b := run()

	if a.Promoted != b.Promoted {
		t.Fatalf("non-deterministic promotion: %v != %v", a.Promoted, b.Promoted)
	}
	if a.MatchesWon != b.MatchesWon || a.MatchesTotal != b.MatchesTotal {
		t.Fatalf("non-deterministic tally: %d/%d != %d/%d", a.MatchesWon, a.MatchesTotal, b.MatchesWon, b.MatchesTotal)
	}
}

// --- input validation --------------------------------------------------------

// TestGateRejectsBadInput asserts Gate rejects mismatched teams, same-version
// candidate/current, and invalid hall-of-fame entries without touching the
// ledger.
func TestGateRejectsBadInput(t *testing.T) {
	elo, lg := newEloAndLedger(t)
	run := scriptedRunner(map[int]gm.Result{})

	cases := []struct {
		name               string
		candidate, current TeamVersion
		hof                []TeamVersion
	}{
		{
			name:      "team mismatch",
			candidate: TeamVersion{Team: arena.TeamRed, Version: 2},
			current:   TeamVersion{Team: arena.TeamBlue, Version: 1},
		},
		{
			name:      "same version",
			candidate: TeamVersion{Team: arena.TeamRed, Version: 1},
			current:   TeamVersion{Team: arena.TeamRed, Version: 1},
		},
		{
			name:      "hof wrong team",
			candidate: TeamVersion{Team: arena.TeamRed, Version: 3},
			current:   TeamVersion{Team: arena.TeamRed, Version: 2},
			hof:       []TeamVersion{{Team: arena.TeamBlue, Version: 1}},
		},
		{
			name:      "hof duplicates current",
			candidate: TeamVersion{Team: arena.TeamRed, Version: 3},
			current:   TeamVersion{Team: arena.TeamRed, Version: 2},
			hof:       []TeamVersion{{Team: arena.TeamRed, Version: 2}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Gate(c.candidate, c.current, elo, lg, run, GateConfig{Matches: 1, HallOfFame: c.hof})
			if err == nil {
				t.Fatalf("expected error for %s, got nil", c.name)
			}
		})
	}
	if got := countKind(t, lg, ledger.KindPromoted); got != 0 {
		t.Fatalf("bad input wrote %d promotion events, want 0", got)
	}
}
