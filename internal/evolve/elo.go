// Package evolve implements the morning loop: debriefing a night, rewriting
// each team's playbook, gating a candidate against the hall of fame, and
// tracking each team version's Elo rating.
//
// This file is the Elo half of the package. It provides the pure rating math
// (expectation and update) and an append-only, SQLite-backed store of rating
// history keyed per team version (Req 6.5: "compute and store an Elo rating per
// team version after every match"). A match here is one game — a night or a
// gate simulation — played between two team versions; recording a match updates
// and persists both versions' ratings in a single call.
//
// # Dependency rules
//
// evolve sits above the engine: it may import arena (for arena.Team). It must
// not import web or llm from this file; the coach that calls the LLM lives in a
// separate file. The Elo math and store here import only arena and the standard
// library plus the pure-Go SQLite driver already used by the ledger.
//
// # Determinism and conservation
//
// None of the rating math or storage reads the wall clock. History rows are
// ordered by an explicit, monotonically incrementing match sequence minted by
// the store, never by time, so replays are reproducible. Ratings are kept as
// float64 end to end — in memory and in SQLite — so that a match's two rating
// deltas sum to exactly zero (property P9, Elo conservation): the loser's delta
// is computed as the negation of the winner's delta, guaranteeing bit-exact
// conservation with no rounding to perturb the sum.
package evolve

import (
	"database/sql"
	"errors"
	"fmt"
	"math"

	"ward-and-wraith/internal/arena"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, same as the ledger.
)

// KFactor is the Elo K-factor, the maximum rating a team version can swing in a
// single match. Fixed at 32 per the design ("Elo: K-factor 32").
const KFactor = 32.0

// StartRating is the rating every team version holds before its first match.
// Fixed at 1200 per the design ("both teams start at 1200").
const StartRating = 1200.0

// Score outcomes for a match from one side's perspective. Elo scores a match on
// [0,1]: a win is 1, a loss is 0, a draw is 0.5. The two sides' scores always
// sum to exactly 1.
const (
	// ScoreWin is the score of the winning side.
	ScoreWin = 1.0
	// ScoreLoss is the score of the losing side.
	ScoreLoss = 0.0
	// ScoreDraw is each side's score in a drawn match.
	ScoreDraw = 0.5
)

// Expected returns the logistic expectation that the side rated ratingA scores
// against the side rated ratingB — a value in (0,1). Two equal ratings yield
// exactly 0.5, and the function is strictly increasing in ratingA (and strictly
// decreasing in ratingB), so a higher-rated side is always expected to score
// more. Expected(a,b) + Expected(b,a) == 1 for all inputs.
func Expected(ratingA, ratingB float64) float64 {
	return 1.0 / (1.0 + math.Pow(10, (ratingB-ratingA)/400.0))
}

// Update returns the new rating for a side that started at rating, was expected
// to score expected, and actually scored score, using the given K-factor:
//
//	rating + k*(score - expected)
//
// Callers that need conservation across a match should prefer UpdateMatch,
// which derives both sides' new ratings so their deltas sum to exactly zero.
func Update(rating, expected, score, k float64) float64 {
	return rating + k*(score-expected)
}

// UpdateMatch applies one match between two sides rated ratingA and ratingB
// where side A scored scoreA (scoreB is implied as 1-scoreA) and returns both
// new ratings.
//
// The two deltas are guaranteed to sum to exactly zero — Elo conservation,
// property P9 — by construction. A single signed integer delta is computed for
// side A (the standard-Elo practice of rounding the swing to whole rating
// points), and side B receives its exact negation. Because ratings start at the
// integer StartRating and only ever change by integer deltas, every rating is
// an integer-valued float64 well within the exactly-representable range, so the
// additions ratingA+delta and ratingB-delta are exact and the deltas cancel
// bit-for-bit with no floating-point residue.
//
// Pass ScoreWin/ScoreLoss/ScoreDraw for scoreA.
func UpdateMatch(ratingA, ratingB, scoreA, k float64) (newA, newB float64) {
	expA := Expected(ratingA, ratingB)
	deltaA := math.Round(k * (scoreA - expA))
	return ratingA + deltaA, ratingB - deltaA
}

// TeamVersion identifies a specific version of a team's playbook. Ratings are
// tracked per team version (Req 6.5), so a promoted playbook starts a fresh
// rating lineage under a new Version while older versions keep their history.
type TeamVersion struct {
	// Team is which side this version belongs to.
	Team arena.Team
	// Version is the 1-based playbook version number for that team.
	Version int
}

// String renders a TeamVersion as "team/vN" for log and error messages.
func (tv TeamVersion) String() string {
	return fmt.Sprintf("%s/v%d", tv.Team, tv.Version)
}

// RatingRecord is one row of rating history: the rating a team version held
// immediately after the match identified by Seq. Both sides of a match produce
// one record each, sharing the same Seq.
type RatingRecord struct {
	// Seq is the match sequence number this record was written for. Matches are
	// numbered 1,2,3,… in the order they are recorded; both participants of a
	// match share its Seq.
	Seq int64
	// Team is the side this record is for.
	Team arena.Team
	// Version is the team version this record is for.
	Version int
	// Rating is the team version's rating immediately after match Seq.
	Rating float64
}

// MatchOutcome reports the ratings of both participants immediately after a
// recorded match, together with the match sequence they were written under.
type MatchOutcome struct {
	// Seq is the sequence number assigned to this match.
	Seq int64
	// A and B are the two participants.
	A, B TeamVersion
	// RatingA and RatingB are the participants' ratings after the match.
	RatingA, RatingB float64
}

// EloStore is an append-only, SQLite-backed history of Elo ratings per team
// version. It never updates or deletes rows: each recorded match appends one
// row per participant, so the full rating trajectory of every team version is
// queryable (e.g. for the web Elo chart). Current ratings are the latest row
// for a given team version, defaulting to StartRating when a version has never
// played.
//
// An EloStore is safe for use by a single night/morning pipeline; it does not
// add its own locking beyond what database/sql provides.
type EloStore struct {
	db *sql.DB
}

// OpenElo opens (creating if absent) an on-disk Elo store at path and ensures
// its schema exists.
func OpenElo(path string) (*EloStore, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("evolve: open elo %q: %w", path, err)
	}
	return newEloStore(db)
}

// OpenEloMemory opens a private in-memory Elo store, intended for tests. The
// connection pool is capped at one connection so the shared in-memory database
// survives between calls, mirroring ledger.OpenMemory.
func OpenEloMemory() (*EloStore, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, fmt.Errorf("evolve: open in-memory elo: %w", err)
	}
	db.SetMaxOpenConns(1)
	return newEloStore(db)
}

func newEloStore(db *sql.DB) (*EloStore, error) {
	s := &EloStore{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the underlying database handle.
func (s *EloStore) Close() error {
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("evolve: close elo: %w", err)
	}
	return nil
}

// eloSchema is append-only history: one row per (match, participant). match_seq
// orders the history deterministically without any wall-clock column. Ratings
// are stored as REAL so conservation holds exactly end to end.
const eloSchema = `
CREATE TABLE IF NOT EXISTS elo_history (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	match_seq INTEGER NOT NULL,
	team      TEXT    NOT NULL,
	version   INTEGER NOT NULL,
	rating    REAL    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_elo_team_version ON elo_history (team, version, match_seq);
CREATE INDEX IF NOT EXISTS idx_elo_match ON elo_history (match_seq);`

func (s *EloStore) migrate() error {
	if _, err := s.db.Exec(eloSchema); err != nil {
		return fmt.Errorf("evolve: migrate elo: %w", err)
	}
	return nil
}

// Rating returns the current rating for a team version: the rating from its
// most recent history row, or StartRating if it has never played a match (Req
// 6.5 default). A zero or negative Version is rejected.
func (s *EloStore) Rating(tv TeamVersion) (float64, error) {
	if tv.Version <= 0 {
		return 0, fmt.Errorf("evolve: rating: invalid version for %s", tv)
	}
	row := s.db.QueryRow(
		`SELECT rating FROM elo_history WHERE team = ? AND version = ? ORDER BY match_seq DESC, id DESC LIMIT 1`,
		string(tv.Team), tv.Version,
	)
	var r float64
	switch err := row.Scan(&r); {
	case errors.Is(err, sql.ErrNoRows):
		return StartRating, nil
	case err != nil:
		return 0, fmt.Errorf("evolve: rating %s: %w", tv, err)
	}
	return r, nil
}

// RecordMatch records the result of a single match between team versions a and
// b, where scoreA is a's score (ScoreWin, ScoreLoss, or ScoreDraw). It reads
// both current ratings (defaulting unseen versions to StartRating), computes the
// updated ratings with conservation guaranteed (UpdateMatch), mints the next
// match sequence, and appends one history row for each participant under that
// sequence — satisfying "store an Elo rating per team version after every
// match". The two appended ratings differ from the prior ratings by equal and
// opposite deltas (property P9).
//
// Both participants must be distinct, valid team versions. The two rows are
// written in a single transaction so a match never leaves only one side
// recorded.
func (s *EloStore) RecordMatch(a, b TeamVersion, scoreA float64) (MatchOutcome, error) {
	if a.Version <= 0 || b.Version <= 0 {
		return MatchOutcome{}, fmt.Errorf("evolve: record match: invalid version (%s vs %s)", a, b)
	}
	if a == b {
		return MatchOutcome{}, fmt.Errorf("evolve: record match: a and b are the same team version %s", a)
	}
	if scoreA != ScoreWin && scoreA != ScoreLoss && scoreA != ScoreDraw {
		return MatchOutcome{}, fmt.Errorf("evolve: record match: invalid scoreA %v", scoreA)
	}

	ra, err := s.Rating(a)
	if err != nil {
		return MatchOutcome{}, err
	}
	rb, err := s.Rating(b)
	if err != nil {
		return MatchOutcome{}, err
	}

	newA, newB := UpdateMatch(ra, rb, scoreA, KFactor)

	seq, err := s.nextMatchSeq()
	if err != nil {
		return MatchOutcome{}, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return MatchOutcome{}, fmt.Errorf("evolve: record match: begin: %w", err)
	}
	if err := appendRow(tx, seq, a, newA); err != nil {
		_ = tx.Rollback()
		return MatchOutcome{}, err
	}
	if err := appendRow(tx, seq, b, newB); err != nil {
		_ = tx.Rollback()
		return MatchOutcome{}, err
	}
	if err := tx.Commit(); err != nil {
		return MatchOutcome{}, fmt.Errorf("evolve: record match: commit: %w", err)
	}

	return MatchOutcome{Seq: seq, A: a, B: b, RatingA: newA, RatingB: newB}, nil
}

func appendRow(tx *sql.Tx, seq int64, tv TeamVersion, rating float64) error {
	_, err := tx.Exec(
		`INSERT INTO elo_history (match_seq, team, version, rating) VALUES (?, ?, ?, ?)`,
		seq, string(tv.Team), tv.Version, rating,
	)
	if err != nil {
		return fmt.Errorf("evolve: append elo row %s seq=%d: %w", tv, seq, err)
	}
	return nil
}

// nextMatchSeq returns the sequence number to assign to the next match: one
// more than the highest match_seq stored, starting at 1 for the first match.
func (s *EloStore) nextMatchSeq() (int64, error) {
	row := s.db.QueryRow(`SELECT COALESCE(MAX(match_seq), 0) FROM elo_history`)
	var max int64
	if err := row.Scan(&max); err != nil {
		return 0, fmt.Errorf("evolve: next match seq: %w", err)
	}
	return max + 1, nil
}

// History returns every rating record for one team across all its versions, in
// ascending match-sequence order (ties broken by insertion order). This is the
// data the web Elo chart renders as a rating curve over time.
func (s *EloStore) History(team arena.Team) ([]RatingRecord, error) {
	rows, err := s.db.Query(
		`SELECT match_seq, team, version, rating FROM elo_history WHERE team = ? ORDER BY match_seq ASC, id ASC`,
		string(team),
	)
	if err != nil {
		return nil, fmt.Errorf("evolve: history %s: %w", team, err)
	}
	defer rows.Close()
	return scanRecords(rows, team)
}

// VersionHistory returns the rating records for a single team version in
// ascending match-sequence order.
func (s *EloStore) VersionHistory(tv TeamVersion) ([]RatingRecord, error) {
	if tv.Version <= 0 {
		return nil, fmt.Errorf("evolve: version history: invalid version for %s", tv)
	}
	rows, err := s.db.Query(
		`SELECT match_seq, team, version, rating FROM elo_history WHERE team = ? AND version = ? ORDER BY match_seq ASC, id ASC`,
		string(tv.Team), tv.Version,
	)
	if err != nil {
		return nil, fmt.Errorf("evolve: version history %s: %w", tv, err)
	}
	defer rows.Close()
	return scanRecords(rows, tv.Team)
}

func scanRecords(rows *sql.Rows, team arena.Team) ([]RatingRecord, error) {
	var out []RatingRecord
	for rows.Next() {
		var (
			rec     RatingRecord
			teamStr string
		)
		if err := rows.Scan(&rec.Seq, &teamStr, &rec.Version, &rec.Rating); err != nil {
			return nil, fmt.Errorf("evolve: scan elo row for %s: %w", team, err)
		}
		rec.Team = arena.Team(teamStr)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("evolve: elo rows for %s: %w", team, err)
	}
	return out, nil
}

// Len returns the number of history rows stored. Each recorded match contributes
// two rows (one per participant), so Len is twice the number of matches.
func (s *EloStore) Len() (int, error) {
	row := s.db.QueryRow(`SELECT COUNT(*) FROM elo_history`)
	var n int
	if err := row.Scan(&n); err != nil {
		return 0, fmt.Errorf("evolve: elo len: %w", err)
	}
	return n, nil
}
