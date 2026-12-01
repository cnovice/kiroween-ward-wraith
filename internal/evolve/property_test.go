package evolve

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
)

// This file holds the property-based tests for the evolve package's three
// design-named correctness properties (design.md Correctness Properties):
//
//   - P7 Promotion safety (Req 6.3)
//   - P8 Immutability      (Req 6.4)
//   - P9 Elo conservation  (Req 6.5)
//
// They use pgregory.net/rapid (the same framework the llm provider tests use)
// and the package-internal API, so they can reach the unexported gate helpers
// and the EloStore the same way gate_test.go does. Every draw is small and no
// test reads the wall clock, so the suite is fast and deterministic.

// TestP9EloConservation verifies property P9 (Elo conservation): for any match,
// the sum of the two sides' rating deltas is exactly zero. The design rounds a
// match's rating swing to whole points and gives the loser the exact negation
// of the winner's delta, so conservation holds bit-for-bit, not merely within a
// floating-point tolerance.
//
// Two forms are checked. The pure-math form drives UpdateMatch directly across a
// wide range of ratings (including equal ratings) and every score outcome. The
// store form records a sequence of matches between exactly two team versions
// and asserts their ratings always sum to twice StartRating — total rating is
// conserved because only those two participants ever play — which ties the
// pure-math conservation to the persisted history.
//
// Validates: Requirement 6.5 (P9 Elo conservation)
func TestP9EloConservation(t *testing.T) {
	// Pure-math form: the two deltas of any single match cancel exactly.
	t.Run("pure math UpdateMatch", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			// A wide rating range that includes the extremes and, because the
			// range is drawn independently for each side, plenty of equal-rating
			// pairs.
			ra := float64(rapid.IntRange(100, 3000).Draw(rt, "ratingA"))
			rb := float64(rapid.IntRange(100, 3000).Draw(rt, "ratingB"))
			scoreA := rapid.SampledFrom([]float64{ScoreWin, ScoreLoss, ScoreDraw}).Draw(rt, "scoreA")

			newA, newB := UpdateMatch(ra, rb, scoreA, KFactor)

			deltaA := newA - ra
			deltaB := newB - rb
			if deltaA+deltaB != 0 {
				rt.Fatalf("deltas do not conserve: ra=%v rb=%v scoreA=%v -> newA=%v newB=%v (deltaA=%v, deltaB=%v, sum=%v)",
					ra, rb, scoreA, newA, newB, deltaA, deltaB, deltaA+deltaB)
			}
		})
	})

	// Store form: across a sequence of recorded matches between one Red and one
	// Blue version, the two ratings always sum to 2*StartRating — because only
	// those two participants exist, total rating is conserved after every match.
	t.Run("store RecordMatch conserves total", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			elo, err := OpenEloMemory()
			if err != nil {
				rt.Fatalf("open elo: %v", err)
			}
			defer func() { _ = elo.Close() }()

			red := TeamVersion{Team: arena.TeamRed, Version: 1}
			blue := TeamVersion{Team: arena.TeamBlue, Version: 1}

			matches := rapid.IntRange(1, 20).Draw(rt, "matches")
			for i := 0; i < matches; i++ {
				scoreA := rapid.SampledFrom([]float64{ScoreWin, ScoreLoss, ScoreDraw}).
					Draw(rt, fmt.Sprintf("scoreA-%d", i))

				if _, err := elo.RecordMatch(red, blue, scoreA); err != nil {
					rt.Fatalf("record match %d: %v", i, err)
				}

				rRed, err := elo.Rating(red)
				if err != nil {
					rt.Fatalf("rating red after match %d: %v", i, err)
				}
				rBlue, err := elo.Rating(blue)
				if err != nil {
					rt.Fatalf("rating blue after match %d: %v", i, err)
				}
				if rRed+rBlue != 2*StartRating {
					rt.Fatalf("total rating not conserved after match %d: red=%v blue=%v sum=%v, want %v",
						i, rRed, rBlue, rRed+rBlue, 2*StartRating)
				}
			}
		})
	})
}

// TestP7PromotionSafety verifies property P7 (promotion safety): for any gate
// result without a majority win, the current playbook version is unchanged.
//
// A scripted MatchRunner (as in gate_test.go) makes each gate match's winner a
// deterministic function of rapid-drawn, per-opponent outcomes: for a given
// opponent the candidate either strictly out-performs it (wins every match
// against it) or under-performs (loses every match), with no ties at the
// match-scoring level. That lets the test compute the exact expected win tally
// from its draws and assert the gate's threshold behaviour precisely — both the
// safe direction (no majority => no promotion, nothing written, current
// unchanged) and the positive direction (strict majority => promoted, exactly
// one KindPromoted event). Exact even splits are included so the boundary (a
// tie is not a majority) is pinned.
//
// Validates: Requirement 6.3 (P7 Promotion safety)
func TestP7PromotionSafety(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		elo, err := OpenEloMemory()
		if err != nil {
			rt.Fatalf("open elo: %v", err)
		}
		defer func() { _ = elo.Close() }()
		lg, err := ledger.OpenMemory()
		if err != nil {
			rt.Fatalf("open ledger: %v", err)
		}
		defer func() { _ = lg.Close() }()

		// A Red candidate (version 100) gated against a current version plus a
		// drawn number of hall-of-fame opponents, all Red so the gate accepts
		// them. Versions are small, distinct, and never equal to the candidate.
		const candVersion = 100
		candidate := TeamVersion{Team: arena.TeamRed, Version: candVersion}
		current := TeamVersion{Team: arena.TeamRed, Version: 1}

		// Draw up to MaxHallOfFame hall-of-fame opponents with distinct versions
		// in [2, 50]; the current version (1) is always the first opponent.
		hofCount := rapid.IntRange(0, MaxHallOfFame).Draw(rt, "hofCount")
		usedVersions := map[int]struct{}{1: {}, candVersion: {}}
		var hof []TeamVersion
		for i := 0; i < hofCount; i++ {
			v := rapid.IntRange(2, 50).
				Filter(func(x int) bool { _, dup := usedVersions[x]; return !dup }).
				Draw(rt, fmt.Sprintf("hofVersion-%d", i))
			usedVersions[v] = struct{}{}
			hof = append(hof, TeamVersion{Team: arena.TeamRed, Version: v})
		}

		matches := rapid.IntRange(1, 4).Draw(rt, "matches")

		// The opponent order the gate uses: current first, then the hall of fame
		// sorted ascending by version (gateOpponents). Reproduce that order so
		// the expected win count matches the gate's traversal.
		opponents, err := gateOpponents(candidate, current, hof)
		if err != nil {
			rt.Fatalf("gate opponents: %v", err)
		}

		// For each opponent, draw whether the candidate out-performs it. The
		// scripted runner encodes the result per opponent version: an opponent
		// the candidate beats breaches slowly (Turns 10); one it loses to
		// breaches fast (Turns 1). The candidate itself always breaches at a
		// middle speed (Turns 5), so it strictly beats "slow" opponents and
		// strictly loses to "fast" ones — no match-level ties.
		byVersion := map[int]gm.Result{
			candVersion: {Winner: gm.WinnerRed, VaultBreached: true, Turns: 5},
		}
		expectedWins := 0
		for i, opp := range opponents {
			beat := rapid.Bool().Draw(rt, fmt.Sprintf("beatsOpponent-%d", i))
			if beat {
				// Opponent is slower than the candidate: candidate wins.
				byVersion[opp.Version] = gm.Result{Winner: gm.WinnerRed, VaultBreached: true, Turns: 10}
				expectedWins += matches
			} else {
				// Opponent is faster than the candidate: candidate loses.
				byVersion[opp.Version] = gm.Result{Winner: gm.WinnerRed, VaultBreached: true, Turns: 1}
			}
		}

		run := scriptedRunner(byVersion)

		total := len(opponents) * matches
		strictMajority := expectedWins*2 > total

		res, err := Gate(candidate, current, elo, lg, run,
			GateConfig{Matches: matches, HallOfFame: hof, BaseSeed: 7})
		if err != nil {
			rt.Fatalf("gate: %v", err)
		}

		// The tally the gate measured must equal what the scripted outcomes imply.
		if res.MatchesTotal != total {
			rt.Fatalf("MatchesTotal = %d, want %d", res.MatchesTotal, total)
		}
		if res.MatchesWon != expectedWins {
			rt.Fatalf("MatchesWon = %d, want %d", res.MatchesWon, expectedWins)
		}

		promotions := countPromotions(rt, lg)

		// The biconditional pins the exact threshold: Promoted iff strict
		// majority, in both directions.
		if res.Promoted != strictMajority {
			rt.Fatalf("Promoted = %v, want %v (won %d of %d)",
				res.Promoted, strictMajority, expectedWins, total)
		}

		if strictMajority {
			// Positive direction: exactly one promotion event, and it carries a seq.
			if promotions != 1 {
				rt.Fatalf("KindPromoted count = %d on a majority win, want 1", promotions)
			}
			if res.PromotionSeq == 0 {
				rt.Fatalf("PromotionSeq = 0 on a promotion, want the appended event's seq")
			}
		} else {
			// Promotion safety (P7): nothing written, nothing to point at, and the
			// caller's current-version value is untouched.
			if promotions != 0 {
				rt.Fatalf("KindPromoted count = %d without a majority, want 0 (P7)", promotions)
			}
			if res.PromotionSeq != 0 {
				rt.Fatalf("PromotionSeq = %d without a majority, want 0 (P7)", res.PromotionSeq)
			}
			if current.Version != 1 {
				rt.Fatalf("current version changed to %d, want unchanged at 1 (P7)", current.Version)
			}
		}
	})
}

// countPromotions returns how many KindPromoted events the ledger holds.
func countPromotions(rt *rapid.T, lg *ledger.Store) int {
	all, err := lg.All()
	if err != nil {
		rt.Fatalf("ledger all: %v", err)
	}
	n := 0
	for _, e := range all {
		if e.Kind == ledger.KindPromoted {
			n++
		}
	}
	return n
}

// TestP8Immutability verifies property P8 (immutability): across any sequence of
// playbook writes (the morning loop's promotions), no existing playbook file's
// content ever changes.
//
// The test draws a sequence of candidate writes into a fresh temp dir — random
// teams and distinct versions with distinct non-empty bodies — snapshotting each
// file's bytes the moment it is first written. It then draws an attempt to
// re-write an already-written (team, version) with a DIFFERENT body and asserts
// WriteCandidate refuses with os.ErrExist and leaves the file byte-for-byte
// unchanged. Finally it re-reads every previously-written file and asserts each
// still matches its original snapshot, so no write anywhere in the sequence
// mutated an existing file.
//
// Validates: Requirement 6.4 (P8 Immutability)
func TestP8Immutability(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		baseDir := t.TempDir()

		// Snapshot of each written file's original bytes, keyed by path.
		snapshots := make(map[string][]byte)
		// Track which (team, version) slots are already occupied so re-writes can
		// target an existing one.
		type slot struct {
			team    arena.Team
			version int
		}
		var written []slot
		occupied := make(map[slot]struct{})

		teams := []arena.Team{arena.TeamRed, arena.TeamBlue}

		writes := rapid.IntRange(1, 10).Draw(rt, "writes")
		for i := 0; i < writes; i++ {
			team := rapid.SampledFrom(teams).Draw(rt, fmt.Sprintf("team-%d", i))
			// Small positive versions; the (team, version) pair must be free so
			// each first write genuinely creates a new file.
			version := rapid.IntRange(1, 8).
				Filter(func(v int) bool {
					_, dup := occupied[slot{team, v}]
					return !dup
				}).
				Draw(rt, fmt.Sprintf("version-%d", i))

			// A non-empty body; the "body %d" prefix (with the write index) makes
			// each candidate's body distinct from the others in the sequence.
			bodyText := rapid.StringMatching(`[a-zA-Z0-9 ]{1,40}`).Draw(rt, fmt.Sprintf("body-%d", i))
			body := fmt.Sprintf("body %d: %s", i, bodyText)

			path, err := WriteCandidate(baseDir, Candidate{
				Team:         team,
				Version:      version,
				Parent:       fmt.Sprintf("v%d", version-1),
				CreatedNight: i,
				Body:         body,
			})
			if err != nil {
				rt.Fatalf("write %s v%d: %v", team, version, err)
			}

			got, err := os.ReadFile(path)
			if err != nil {
				rt.Fatalf("read back %s: %v", path, err)
			}
			snapshots[path] = got
			occupied[slot{team, version}] = struct{}{}
			written = append(written, slot{team, version})
		}

		// Attempt to overwrite an already-written slot with different content; the
		// write must be refused and the file left untouched.
		target := rapid.SampledFrom(written).Draw(rt, "overwriteTarget")
		targetPath := filepath.Join(baseDir, string(target.team), fmt.Sprintf("v%d.md", target.version))
		original := snapshots[targetPath]

		_, err := WriteCandidate(baseDir, Candidate{
			Team:         target.team,
			Version:      target.version,
			Parent:       "vX",
			CreatedNight: 999,
			Body:         "DIFFERENT body that must never be written to disk",
		})
		if err == nil {
			rt.Fatalf("re-write of %s v%d succeeded, want refusal (P8)", target.team, target.version)
		}
		if !errors.Is(err, os.ErrExist) {
			rt.Fatalf("re-write error = %v, want os.ErrExist (P8)", err)
		}

		after, err := os.ReadFile(targetPath)
		if err != nil {
			rt.Fatalf("re-read %s: %v", targetPath, err)
		}
		if string(after) != string(original) {
			rt.Fatalf("file %s changed after a refused overwrite (P8):\n before: %q\n after:  %q",
				targetPath, original, after)
		}

		// Every previously-written file must still hold its original bytes. The
		// iteration order over snapshots does not affect the assertion (each file
		// is checked independently against its own snapshot).
		for path, want := range snapshots {
			got, err := os.ReadFile(path)
			if err != nil {
				rt.Fatalf("final re-read %s: %v", path, err)
			}
			if string(got) != string(want) {
				rt.Fatalf("file %s content changed over the sequence (P8):\n before: %q\n after:  %q",
					path, want, got)
			}
		}
	})
}
