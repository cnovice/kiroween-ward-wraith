package evolve

import (
	"math"
	"testing"

	"ward-and-wraith/internal/arena"
)

const eps = 1e-9

// TestExpectedEqualRatings: equal ratings expect a 0.5 score.
func TestExpectedEqualRatings(t *testing.T) {
	for _, r := range []float64{0, 1200, 2400, -300} {
		if got := Expected(r, r); math.Abs(got-0.5) > eps {
			t.Errorf("Expected(%v,%v) = %v, want 0.5", r, r, got)
		}
	}
}

// TestExpectedMonotonic: Expected is strictly increasing in the first rating
// and strictly decreasing in the second, and the two perspectives sum to 1.
func TestExpectedMonotonic(t *testing.T) {
	base := 1200.0
	prev := Expected(base-800, base)
	for d := -800.0; d <= 800.0; d += 50 {
		cur := Expected(base+d, base)
		if cur < prev {
			t.Fatalf("Expected not monotonically increasing in ratingA at d=%v: %v < %v", d, cur, prev)
		}
		prev = cur
		// Complementary symmetry: E(a,b) + E(b,a) == 1.
		if sum := Expected(base+d, base) + Expected(base, base+d); math.Abs(sum-1) > eps {
			t.Fatalf("Expected(a,b)+Expected(b,a) = %v, want 1 at d=%v", sum, d)
		}
	}
}

// TestUpdateMatchDirectionAndConservation: a win raises the winner and lowers
// the loser, and the two deltas sum to exactly zero (P9 conservation). Tested
// across several rating pairs.
func TestUpdateMatchDirectionAndConservation(t *testing.T) {
	pairs := [][2]float64{
		{1200, 1200},
		{1200, 1400},
		{1600, 1200},
		{1000, 1000},
		{800, 2200},
		{1234.5, 1189.25},
	}
	for _, p := range pairs {
		ra, rb := p[0], p[1]
		newA, newB := UpdateMatch(ra, rb, ScoreWin, KFactor)

		if newA <= ra {
			t.Errorf("winner not raised: UpdateMatch(%v,%v,win): newA=%v <= ra=%v", ra, rb, newA, ra)
		}
		if newB >= rb {
			t.Errorf("loser not lowered: UpdateMatch(%v,%v,win): newB=%v >= rb=%v", ra, rb, newB, rb)
		}

		// P9: the sum of deltas must be exactly zero.
		deltaSum := (newA - ra) + (newB - rb)
		if deltaSum != 0 {
			t.Errorf("conservation broken for (%v,%v): delta sum = %v, want exactly 0", ra, rb, deltaSum)
		}
		// Equivalently, total rating is conserved exactly.
		if (newA + newB) != (ra + rb) {
			t.Errorf("total rating not conserved for (%v,%v): %v != %v", ra, rb, newA+newB, ra+rb)
		}
	}
}

// TestUpdateMatchDrawConservation: a draw also conserves rating exactly.
func TestUpdateMatchDrawConservation(t *testing.T) {
	ra, rb := 1300.0, 1100.0
	newA, newB := UpdateMatch(ra, rb, ScoreDraw, KFactor)
	if (newA + newB) != (ra + rb) {
		t.Errorf("draw not conserved: %v != %v", newA+newB, ra+rb)
	}
	// The higher-rated side was expected to win, so a draw should lower it.
	if newA >= ra {
		t.Errorf("draw should lower the favorite: newA=%v >= ra=%v", newA, ra)
	}
}

// TestUpdateConvenience: Update matches the textbook formula.
func TestUpdateConvenience(t *testing.T) {
	// Equal ratings, a win: delta = K*(1 - 0.5) = 16.
	got := Update(1200, 0.5, ScoreWin, KFactor)
	if math.Abs(got-1216) > eps {
		t.Errorf("Update(1200,0.5,win,32) = %v, want 1216", got)
	}
}

// TestRatingDefaultsToStart: an unseen team version rates at StartRating.
func TestRatingDefaultsToStart(t *testing.T) {
	s := newMemStore(t)
	for _, tv := range []TeamVersion{
		{Team: arena.TeamRed, Version: 1},
		{Team: arena.TeamBlue, Version: 1},
		{Team: arena.TeamRed, Version: 5},
	} {
		got, err := s.Rating(tv)
		if err != nil {
			t.Fatalf("Rating(%s): %v", tv, err)
		}
		if got != StartRating {
			t.Errorf("Rating(%s) = %v, want StartRating=%v", tv, got, StartRating)
		}
	}
}

// TestRecordMatchAppendsAndReflectsLatest: recording N matches appends 2N rows
// with increasing match seq, and the latest rating reflects the last match.
func TestRecordMatchAppendsAndReflectsLatest(t *testing.T) {
	s := newMemStore(t)
	red := TeamVersion{Team: arena.TeamRed, Version: 1}
	blue := TeamVersion{Team: arena.TeamBlue, Version: 1}

	const n = 4
	var lastRed, lastBlue float64
	for i := 0; i < n; i++ {
		// Red wins every match.
		out, err := s.RecordMatch(red, blue, ScoreWin)
		if err != nil {
			t.Fatalf("RecordMatch #%d: %v", i+1, err)
		}
		if out.Seq != int64(i+1) {
			t.Errorf("match #%d: Seq = %d, want %d", i+1, out.Seq, i+1)
		}
		lastRed, lastBlue = out.RatingA, out.RatingB
	}

	rows, err := s.Len()
	if err != nil {
		t.Fatalf("Len: %v", err)
	}
	if rows != 2*n {
		t.Errorf("history rows = %d, want %d (2 per match)", rows, 2*n)
	}

	// Latest rating reflects the last match outcome.
	gotRed, err := s.Rating(red)
	if err != nil {
		t.Fatalf("Rating(red): %v", err)
	}
	gotBlue, err := s.Rating(blue)
	if err != nil {
		t.Fatalf("Rating(blue): %v", err)
	}
	if gotRed != lastRed {
		t.Errorf("latest red rating = %v, want %v", gotRed, lastRed)
	}
	if gotBlue != lastBlue {
		t.Errorf("latest blue rating = %v, want %v", gotBlue, lastBlue)
	}

	// Winner climbed above start, loser fell below.
	if gotRed <= StartRating {
		t.Errorf("winning team rating %v did not rise above %v", gotRed, StartRating)
	}
	if gotBlue >= StartRating {
		t.Errorf("losing team rating %v did not fall below %v", gotBlue, StartRating)
	}

	// Per-match conservation: every match seq's two rows sum to the same total
	// as the two teams held before the run (2*StartRating), because the only
	// two participants are red and blue.
	redHist, err := s.History(arena.TeamRed)
	if err != nil {
		t.Fatalf("History(red): %v", err)
	}
	blueHist, err := s.History(arena.TeamBlue)
	if err != nil {
		t.Fatalf("History(blue): %v", err)
	}
	if len(redHist) != n || len(blueHist) != n {
		t.Fatalf("per-team history lengths = red:%d blue:%d, want %d each", len(redHist), len(blueHist), n)
	}
	for i := 0; i < n; i++ {
		if redHist[i].Seq != int64(i+1) || blueHist[i].Seq != int64(i+1) {
			t.Errorf("match #%d seq mismatch: red=%d blue=%d", i+1, redHist[i].Seq, blueHist[i].Seq)
		}
		if total := redHist[i].Rating + blueHist[i].Rating; math.Abs(total-2*StartRating) > eps {
			t.Errorf("match #%d total rating = %v, want %v (conserved)", i+1, total, 2*StartRating)
		}
	}
}

// TestRecordMatchPersistsPerVersion: separate versions keep separate lineages,
// each defaulting to StartRating when first seen.
func TestRecordMatchPersistsPerVersion(t *testing.T) {
	s := newMemStore(t)
	redV1 := TeamVersion{Team: arena.TeamRed, Version: 1}
	blueV1 := TeamVersion{Team: arena.TeamBlue, Version: 1}
	redV2 := TeamVersion{Team: arena.TeamRed, Version: 2}

	if _, err := s.RecordMatch(redV1, blueV1, ScoreWin); err != nil {
		t.Fatalf("RecordMatch v1: %v", err)
	}

	// redV2 has never played, so it starts fresh.
	got, err := s.Rating(redV2)
	if err != nil {
		t.Fatalf("Rating(redV2): %v", err)
	}
	if got != StartRating {
		t.Errorf("redV2 rating = %v, want StartRating=%v", got, StartRating)
	}

	// redV1 has a non-start rating after its win.
	gotV1, err := s.Rating(redV1)
	if err != nil {
		t.Fatalf("Rating(redV1): %v", err)
	}
	if gotV1 == StartRating {
		t.Errorf("redV1 rating still at start after a win: %v", gotV1)
	}
}

// TestInMemoryRoundTrip: values written round-trip through the in-memory store.
func TestInMemoryRoundTrip(t *testing.T) {
	s := newMemStore(t)
	red := TeamVersion{Team: arena.TeamRed, Version: 3}
	blue := TeamVersion{Team: arena.TeamBlue, Version: 2}

	out, err := s.RecordMatch(red, blue, ScoreLoss) // red loses
	if err != nil {
		t.Fatalf("RecordMatch: %v", err)
	}

	hist, err := s.VersionHistory(red)
	if err != nil {
		t.Fatalf("VersionHistory(red): %v", err)
	}
	if len(hist) != 1 {
		t.Fatalf("red version history len = %d, want 1", len(hist))
	}
	rec := hist[0]
	if rec.Team != arena.TeamRed || rec.Version != 3 {
		t.Errorf("record identity = %s/v%d, want red/v3", rec.Team, rec.Version)
	}
	if rec.Seq != out.Seq {
		t.Errorf("record seq = %d, want %d", rec.Seq, out.Seq)
	}
	if rec.Rating != out.RatingA {
		t.Errorf("record rating = %v, want %v", rec.Rating, out.RatingA)
	}
	// Red lost, so its rating dropped below start.
	if rec.Rating >= StartRating {
		t.Errorf("losing red rating %v did not drop below %v", rec.Rating, StartRating)
	}
}

// TestRecordMatchRejectsBadInput: invalid versions, self-match, and bad scores
// are rejected without panicking.
func TestRecordMatchRejectsBadInput(t *testing.T) {
	s := newMemStore(t)
	red := TeamVersion{Team: arena.TeamRed, Version: 1}
	blue := TeamVersion{Team: arena.TeamBlue, Version: 1}

	if _, err := s.RecordMatch(TeamVersion{Team: arena.TeamRed, Version: 0}, blue, ScoreWin); err == nil {
		t.Error("expected error for zero version")
	}
	if _, err := s.RecordMatch(red, red, ScoreWin); err == nil {
		t.Error("expected error for self-match")
	}
	if _, err := s.RecordMatch(red, blue, 0.75); err == nil {
		t.Error("expected error for invalid score")
	}
	if _, err := s.Rating(TeamVersion{Team: arena.TeamRed, Version: 0}); err == nil {
		t.Error("expected error for Rating with zero version")
	}
}

func newMemStore(t *testing.T) *EloStore {
	t.Helper()
	s, err := OpenEloMemory()
	if err != nil {
		t.Fatalf("OpenEloMemory: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
