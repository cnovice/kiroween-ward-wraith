package commentary

import (
	"sync"
	"testing"
)

// recordingSink collects delivered lines in order, safely across goroutines.
type recordingSink struct {
	mu    sync.Mutex
	lines []CommentaryLine
}

func (r *recordingSink) Deliver(line CommentaryLine) {
	r.mu.Lock()
	r.lines = append(r.lines, line)
	r.mu.Unlock()
}

func (r *recordingSink) snapshot() []CommentaryLine {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]CommentaryLine, len(r.lines))
	copy(out, r.lines)
	return out
}

// line is a tiny helper that builds a distinguishable line for ordering checks.
func line(trigger Trigger, themed string) CommentaryLine {
	return CommentaryLine{Role: RoleCaster, Trigger: trigger, Themed: themed, Real: "real:" + themed}
}

// TestPipelineQueueAndResume is the core refined-Req-9.4 behavior: while the
// whistle is down, NO lines are delivered; when the ruling resolves (predicate
// flips to not-paused), ALL held lines are delivered IN ORDER, none dropped.
func TestPipelineQueueAndResume(t *testing.T) {
	var paused bool
	sink := &recordingSink{}
	p := NewPipeline(sink, func() bool { return paused })

	// A live line before the whistle is delivered immediately.
	p.Emit(line(TriggerBreach, "pre-whistle"))
	if got := len(sink.snapshot()); got != 1 {
		t.Fatalf("live line before pause: delivered %d, want 1", got)
	}

	// Whistle fires: hold several lines (including one for the ruling itself).
	paused = true
	held := []CommentaryLine{
		line(TriggerTrapSprung, "during-1"),
		line(TriggerRejectionStreak, "during-2-ruling"),
		line(TriggerBreach, "during-3"),
	}
	for _, l := range held {
		p.Emit(l)
	}

	// Nothing may be delivered while paused (queue, do not discard or coalesce).
	if got := len(sink.snapshot()); got != 1 {
		t.Fatalf("delivered %d lines while paused, want 0 new (still 1 total)", got)
	}
	if p.Pending() != len(held) {
		t.Fatalf("Pending = %d, want %d held", p.Pending(), len(held))
	}

	// Ruling resolves: the whistle lifts and the queue drains in order.
	paused = false
	p.Resume()

	got := sink.snapshot()
	want := []string{"pre-whistle", "during-1", "during-2-ruling", "during-3"}
	if len(got) != len(want) {
		t.Fatalf("after resume: delivered %d lines, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Themed != w {
			t.Errorf("delivery order wrong at %d: got %q, want %q", i, got[i].Themed, w)
		}
	}
	if p.Pending() != 0 {
		t.Errorf("queue not drained: Pending = %d", p.Pending())
	}
}

// TestPipelineResumeViaNextEmit verifies the alternative drain path: after the
// pause lifts, the next live Emit drains the held queue first (in order) and
// then delivers the new line last — the held lines are never jumped ahead of.
func TestPipelineResumeViaNextEmit(t *testing.T) {
	var paused bool
	sink := &recordingSink{}
	p := NewPipeline(sink, func() bool { return paused })

	paused = true
	p.Emit(line(TriggerBreach, "held-1"))
	p.Emit(line(TriggerBreach, "held-2"))
	if len(sink.snapshot()) != 0 {
		t.Fatalf("lines delivered while paused")
	}

	paused = false
	p.Emit(line(TriggerVaultReached, "live-after"))

	got := sink.snapshot()
	want := []string{"held-1", "held-2", "live-after"}
	if len(got) != len(want) {
		t.Fatalf("delivered %d, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Themed != w {
			t.Errorf("order at %d: got %q want %q", i, got[i].Themed, w)
		}
	}
}

// TestPipelinePrematureResumeLeaksNothing verifies that calling Resume while
// still paused delivers nothing (the predicate still reports down), so a
// premature Resume cannot leak a held line.
func TestPipelinePrematureResumeLeaksNothing(t *testing.T) {
	paused := true
	sink := &recordingSink{}
	p := NewPipeline(sink, func() bool { return paused })

	p.Emit(line(TriggerBreach, "held"))
	p.Resume() // still paused -> no-op
	if len(sink.snapshot()) != 0 {
		t.Fatalf("premature Resume leaked a line")
	}
	if p.Pending() != 1 {
		t.Fatalf("Pending = %d, want 1 still held", p.Pending())
	}
}

// TestPipelineNoPredicateDeliversLive verifies that with no pause predicate the
// Pipeline always delivers live (a Pipeline with no referee wired streams).
func TestPipelineNoPredicateDeliversLive(t *testing.T) {
	sink := &recordingSink{}
	p := NewPipeline(sink, nil)
	p.Emit(line(TriggerBreach, "a"))
	p.Emit(line(TriggerBreach, "b"))
	if got := sink.snapshot(); len(got) != 2 {
		t.Fatalf("delivered %d, want 2", len(got))
	}
}

// TestPipelineMultiplePauseCycles verifies ordering is preserved across more
// than one pause/resume cycle: each held batch drains in order before the next.
func TestPipelineMultiplePauseCycles(t *testing.T) {
	var paused bool
	sink := &recordingSink{}
	p := NewPipeline(sink, func() bool { return paused })

	paused = true
	p.Emit(line(TriggerBreach, "c1-a"))
	p.Emit(line(TriggerBreach, "c1-b"))
	paused = false
	p.Resume()

	paused = true
	p.Emit(line(TriggerBreach, "c2-a"))
	paused = false
	p.Resume()

	p.Emit(line(TriggerBreach, "live"))

	got := sink.snapshot()
	want := []string{"c1-a", "c1-b", "c2-a", "live"}
	if len(got) != len(want) {
		t.Fatalf("delivered %d, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Themed != w {
			t.Errorf("order at %d: got %q want %q", i, got[i].Themed, w)
		}
	}
}
