package evolve

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/crew"
	"ward-and-wraith/internal/llm"
)

// sampleParent is a minimal valid v1 playbook for a team, standing in for one
// read from disk with crew.ParsePlaybook.
func sampleParent(team arena.Team) crew.Playbook {
	return crew.Playbook{
		Team:         string(team),
		Version:      1,
		Parent:       "none",
		CreatedNight: 0,
		Body:         "# " + string(team) + " v1\n\nGo down, take the shortest open path, exfiltrate on arrival.",
	}
}

// sampleSummary is a representative debrief summary with rejections and a novel
// move so the prompt exercises every branch.
func sampleSummary(team arena.Team) Summary {
	return Summary{
		Team:             team,
		Won:              false,
		Wins:             0,
		Losses:           1,
		MovesAttempted:   10,
		MovesApplied:     7,
		MovesRejected:    3,
		Rejections:       []RejectionReason{{Reason: "not-adjacent", Count: 2}, {Reason: "budget-exhausted", Count: 1}},
		BreachesAchieved: 2,
		BreachesSuffered: 1,
		VaultExfiltrated: false,
		NovelMoves:       1,
		NovelMoveKinds:   []string{"act"},
	}
}

// TestProposeShape checks that Propose bumps the version, points Parent at the
// prior version, stamps the created night, and yields a non-empty body
// (Requirement 6.2).
func TestProposeShape(t *testing.T) {
	coach := NewCoach(llm.NewMock(), 42)
	parent := sampleParent(arena.TeamRed)

	cand, err := coach.Propose(context.Background(), arena.TeamRed, parent, sampleSummary(arena.TeamRed), 1)
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}
	if cand.Team != arena.TeamRed {
		t.Errorf("team: got %q, want red", cand.Team)
	}
	if cand.Version != 2 {
		t.Errorf("version: got %d, want 2", cand.Version)
	}
	if cand.Parent != "v1" {
		t.Errorf("parent: got %q, want v1", cand.Parent)
	}
	if cand.CreatedNight != 1 {
		t.Errorf("created_night: got %d, want 1", cand.CreatedNight)
	}
	if strings.TrimSpace(cand.Body) == "" {
		t.Error("body is empty, want non-empty rewrite")
	}
}

// TestProposeDeterministic checks that with the mock provider the same inputs
// yield an identical candidate, so the morning loop replays offline bit-for-bit.
func TestProposeDeterministic(t *testing.T) {
	parent := sampleParent(arena.TeamBlue)
	sum := sampleSummary(arena.TeamBlue)

	a, err := NewCoach(llm.NewMock(), 7).Propose(context.Background(), arena.TeamBlue, parent, sum, 3)
	if err != nil {
		t.Fatalf("Propose a: %v", err)
	}
	b, err := NewCoach(llm.NewMock(), 7).Propose(context.Background(), arena.TeamBlue, parent, sum, 3)
	if err != nil {
		t.Fatalf("Propose b: %v", err)
	}
	if a != b {
		t.Errorf("non-deterministic candidate:\n a=%+v\n b=%+v", a, b)
	}

	// A different seed must change the body (the mock keys on the seed).
	c, err := NewCoach(llm.NewMock(), 8).Propose(context.Background(), arena.TeamBlue, parent, sum, 3)
	if err != nil {
		t.Fatalf("Propose c: %v", err)
	}
	if c.Body == a.Body {
		t.Error("different seed produced identical body; seed is not threaded to the provider")
	}
}

// TestWriteCandidateRoundTrip writes a candidate to a temp dir and reads it back
// with crew.ParsePlaybook, confirming the on-disk format is compatible
// (Requirement 6.4, immutable-file production).
func TestWriteCandidateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	coach := NewCoach(llm.NewMock(), 1)
	cand, err := coach.Propose(context.Background(), arena.TeamRed, sampleParent(arena.TeamRed), sampleSummary(arena.TeamRed), 1)
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}

	path, err := WriteCandidate(dir, cand)
	if err != nil {
		t.Fatalf("WriteCandidate: %v", err)
	}
	want := filepath.Join(dir, "red", "v2.md")
	if path != want {
		t.Errorf("path: got %q, want %q", path, want)
	}

	pb, err := crew.ParsePlaybook(path)
	if err != nil {
		t.Fatalf("ParsePlaybook round-trip: %v", err)
	}
	if pb.Team != "red" {
		t.Errorf("round-trip team: got %q, want red", pb.Team)
	}
	if pb.Version != 2 {
		t.Errorf("round-trip version: got %d, want 2", pb.Version)
	}
	if pb.Parent != "v1" {
		t.Errorf("round-trip parent: got %q, want v1", pb.Parent)
	}
	if pb.CreatedNight != 1 {
		t.Errorf("round-trip created_night: got %d, want 1", pb.CreatedNight)
	}
	if strings.TrimSpace(pb.Body) == "" {
		t.Error("round-trip body is empty")
	}
}

// TestWriteCandidateImmutable confirms the immutability guard: writing the same
// version twice fails and leaves the original file byte-for-byte unchanged
// (Requirement 6.4).
func TestWriteCandidateImmutable(t *testing.T) {
	dir := t.TempDir()
	first := Candidate{
		Team:         arena.TeamBlue,
		Version:      2,
		Parent:       "v1",
		CreatedNight: 1,
		Body:         "# Blue v2\n\nOriginal strategy that must never be overwritten.",
	}
	path, err := WriteCandidate(dir, first)
	if err != nil {
		t.Fatalf("WriteCandidate first: %v", err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read original: %v", err)
	}

	// Second write for the same version, with different content.
	second := first
	second.Body = "# Blue v2\n\nA DIFFERENT strategy that should be rejected."
	if _, err := WriteCandidate(dir, second); err == nil {
		t.Fatal("WriteCandidate second: expected error for existing version, got nil")
	} else if !errors.Is(err, os.ErrExist) {
		t.Errorf("WriteCandidate second: want os.ErrExist, got %v", err)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if string(after) != string(original) {
		t.Errorf("immutable file was modified:\n before: %q\n after:  %q", original, after)
	}
}

// TestProposeTimeout checks the documented timeout handling: an already-expired
// context makes the mock return llm.ErrTimeout, which Propose surfaces as a
// wrapped error while still returning a well-formed, non-empty candidate that
// carries the parent's body forward (Requirement 6.2, degraded path). No panic.
func TestProposeTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled => mock returns ErrTimeout

	coach := NewCoach(llm.NewMock(), 5)
	parent := sampleParent(arena.TeamRed)
	cand, err := coach.Propose(ctx, arena.TeamRed, parent, sampleSummary(arena.TeamRed), 4)
	if err == nil {
		t.Fatal("Propose: expected a timeout error, got nil")
	}
	if !errors.Is(err, llm.ErrTimeout) {
		t.Errorf("Propose: want wrapped llm.ErrTimeout, got %v", err)
	}
	// The carried-forward candidate must still be valid and persistable.
	if cand.Version != 2 || cand.Parent != "v1" || cand.CreatedNight != 4 {
		t.Errorf("carried-forward candidate has wrong metadata: %+v", cand)
	}
	if strings.TrimSpace(cand.Body) == "" {
		t.Error("carried-forward candidate has empty body")
	}
	if !strings.Contains(cand.Body, strings.TrimSpace(parent.Body)) {
		t.Error("carried-forward body does not include the parent's body")
	}

	// It must round-trip through WriteCandidate + ParsePlaybook despite the timeout.
	dir := t.TempDir()
	path, werr := WriteCandidate(dir, cand)
	if werr != nil {
		t.Fatalf("WriteCandidate(carried-forward): %v", werr)
	}
	if _, perr := crew.ParsePlaybook(path); perr != nil {
		t.Fatalf("ParsePlaybook(carried-forward): %v", perr)
	}
}

// TestProposeRejectsBadParent checks input validation: a parent with no version
// is rejected rather than producing a v1 candidate.
func TestProposeRejectsBadParent(t *testing.T) {
	coach := NewCoach(llm.NewMock(), 1)
	bad := crew.Playbook{Team: "red", Version: 0, Body: "x"}
	if _, err := coach.Propose(context.Background(), arena.TeamRed, bad, Summary{Team: arena.TeamRed}, 1); err == nil {
		t.Error("expected error for version-0 parent, got nil")
	}
}
