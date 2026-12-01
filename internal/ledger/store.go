package ledger

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"

	_ "modernc.org/sqlite" // pure-Go SQLite driver
)

// zeroHash is the PrevHash of the genesis event.
var zeroHash [32]byte

// ErrEmpty is returned by Head when the ledger has no events yet.
var ErrEmpty = errors.New("ledger: empty")

// Store is an append-only, hash-chained event log backed by SQLite. It exposes
// only append and read operations; there is no update or delete API, enforcing
// the append-only invariant of Requirement 4.1 at the surface level.
type Store struct {
	db *sql.DB
}

// Open opens (creating if absent) an on-disk SQLite ledger at path and ensures
// the schema exists.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("ledger: open %q: %w", path, err)
	}
	return newStore(db)
}

// OpenMemory opens a private in-memory SQLite ledger, intended for tests. The
// connection pool is limited to one connection so the shared in-memory
// database is not dropped between uses.
func OpenMemory() (*Store, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, fmt.Errorf("ledger: open in-memory: %w", err)
	}
	db.SetMaxOpenConns(1)
	return newStore(db)
}

func newStore(db *sql.DB) (*Store, error) {
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the underlying database handle.
func (s *Store) Close() error {
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("ledger: close: %w", err)
	}
	return nil
}

const schema = `
CREATE TABLE IF NOT EXISTS events (
	seq       INTEGER PRIMARY KEY,
	night     INTEGER NOT NULL,
	turn      INTEGER NOT NULL,
	actor     TEXT    NOT NULL,
	kind      TEXT    NOT NULL,
	body      BLOB    NOT NULL,
	evidence  TEXT    NOT NULL,
	prev_hash BLOB    NOT NULL,
	hash      BLOB    NOT NULL
);`

func (s *Store) migrate() error {
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("ledger: migrate: %w", err)
	}
	return nil
}

// Append assigns the next Seq, links the event to the current head by hash,
// computes the event hash, and inserts it. The supplied event's Seq, PrevHash,
// and Hash fields are ignored and overwritten. Append returns the fully
// populated stored event.
//
// Append validates the evidence tag and never panics on bad input; invalid
// values produce a wrapped error instead.
func (s *Store) Append(e Event) (Event, error) {
	if !e.Evidence.Valid() {
		return Event{}, fmt.Errorf("ledger: append: invalid evidence %q", e.Evidence)
	}
	if e.Kind == "" {
		return Event{}, errors.New("ledger: append: empty kind")
	}

	nextSeq, prev, err := s.nextSeqAndPrev()
	if err != nil {
		return Event{}, err
	}

	e.Seq = nextSeq
	e.PrevHash = prev
	h, err := hashEvent(e)
	if err != nil {
		return Event{}, err
	}
	e.Hash = h

	body := e.Body
	if len(body) == 0 {
		body = []byte("null")
	}
	_, err = s.db.Exec(
		`INSERT INTO events (seq, night, turn, actor, kind, body, evidence, prev_hash, hash)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.Seq, e.Night, e.Turn, e.Actor, string(e.Kind), []byte(body), string(e.Evidence),
		e.PrevHash[:], e.Hash[:],
	)
	if err != nil {
		return Event{}, fmt.Errorf("ledger: append insert seq=%d: %w", e.Seq, err)
	}
	return e, nil
}

// nextSeqAndPrev returns the Seq to assign to the next event and the hash of
// the current head (zeroHash when the ledger is empty).
func (s *Store) nextSeqAndPrev() (uint64, [32]byte, error) {
	row := s.db.QueryRow(`SELECT seq, hash FROM events ORDER BY seq DESC LIMIT 1`)
	var seq uint64
	var hash []byte
	switch err := row.Scan(&seq, &hash); {
	case errors.Is(err, sql.ErrNoRows):
		return 1, zeroHash, nil
	case err != nil:
		return 0, zeroHash, fmt.Errorf("ledger: read head: %w", err)
	}
	var prev [32]byte
	if len(hash) != len(prev) {
		return 0, zeroHash, fmt.Errorf("ledger: corrupt head hash length %d", len(hash))
	}
	copy(prev[:], hash)
	return seq + 1, prev, nil
}

// hashEvent computes sha256(PrevHash || canonical(event without Hash)).
func hashEvent(e Event) ([32]byte, error) {
	canon, err := canonicalBytes(e)
	if err != nil {
		return [32]byte{}, err
	}
	h := sha256.New()
	h.Write(e.PrevHash[:])
	h.Write(canon)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out, nil
}

// Len returns the number of stored events.
func (s *Store) Len() (int, error) {
	row := s.db.QueryRow(`SELECT COUNT(*) FROM events`)
	var n int
	if err := row.Scan(&n); err != nil {
		return 0, fmt.Errorf("ledger: len: %w", err)
	}
	return n, nil
}

// Head returns the most recent event, or ErrEmpty if the ledger has none.
func (s *Store) Head() (Event, error) {
	events, err := s.query(`SELECT seq, night, turn, actor, kind, body, evidence, prev_hash, hash
		FROM events ORDER BY seq DESC LIMIT 1`)
	if err != nil {
		return Event{}, err
	}
	if len(events) == 0 {
		return Event{}, ErrEmpty
	}
	return events[0], nil
}

// All returns every stored event in ascending Seq order.
func (s *Store) All() ([]Event, error) {
	return s.query(`SELECT seq, night, turn, actor, kind, body, evidence, prev_hash, hash
		FROM events ORDER BY seq ASC`)
}

// Get returns the event with the given Seq, or ErrEmpty if not present.
func (s *Store) Get(seq uint64) (Event, error) {
	events, err := s.query(`SELECT seq, night, turn, actor, kind, body, evidence, prev_hash, hash
		FROM events WHERE seq = ?`, seq)
	if err != nil {
		return Event{}, err
	}
	if len(events) == 0 {
		return Event{}, ErrEmpty
	}
	return events[0], nil
}

func (s *Store) query(q string, args ...any) ([]Event, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("ledger: query: %w", err)
	}
	defer rows.Close()

	var out []Event
	for rows.Next() {
		var (
			e        Event
			kind     string
			body     []byte
			evidence string
			prevHash []byte
			hash     []byte
		)
		if err := rows.Scan(&e.Seq, &e.Night, &e.Turn, &e.Actor, &kind, &body, &evidence, &prevHash, &hash); err != nil {
			return nil, fmt.Errorf("ledger: scan: %w", err)
		}
		e.Kind = EventKind(kind)
		e.Evidence = Evidence(evidence)
		if len(body) > 0 {
			e.Body = append([]byte(nil), body...)
		}
		if len(prevHash) != len(e.PrevHash) {
			return nil, fmt.Errorf("ledger: scan seq=%d: bad prev_hash length %d", e.Seq, len(prevHash))
		}
		if len(hash) != len(e.Hash) {
			return nil, fmt.Errorf("ledger: scan seq=%d: bad hash length %d", e.Seq, len(hash))
		}
		copy(e.PrevHash[:], prevHash)
		copy(e.Hash[:], hash)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ledger: rows: %w", err)
	}
	return out, nil
}

// VerifyError describes a specific break discovered by Verify.
type VerifyError struct {
	Seq    uint64
	Reason string
}

func (e *VerifyError) Error() string {
	return fmt.Sprintf("ledger: chain broken at seq=%d: %s", e.Seq, e.Reason)
}

// Verify recomputes the hash chain over every stored event in Seq order and
// reports the chain as broken if any event was altered. Flipping any byte of
// any stored field (body, actor, evidence, stored hash, etc.) causes Verify to
// return a *VerifyError.
//
// Verify checks, for each event in order:
//   - Seq is contiguous starting at 1,
//   - its PrevHash equals the previous event's stored Hash (genesis uses the
//     zero hash),
//   - its stored Hash equals the recomputed hash over PrevHash and canonical
//     bytes.
func (s *Store) Verify() error {
	events, err := s.All()
	if err != nil {
		return err
	}
	prev := zeroHash
	var wantSeq uint64 = 1
	for _, e := range events {
		if e.Seq != wantSeq {
			return &VerifyError{Seq: e.Seq, Reason: fmt.Sprintf("non-contiguous seq, expected %d", wantSeq)}
		}
		if e.PrevHash != prev {
			return &VerifyError{Seq: e.Seq, Reason: "prev_hash does not match previous event hash"}
		}
		got, err := hashEvent(e)
		if err != nil {
			return err
		}
		if got != e.Hash {
			return &VerifyError{Seq: e.Seq, Reason: "stored hash does not match recomputed hash"}
		}
		prev = e.Hash
		wantSeq++
	}
	return nil
}
