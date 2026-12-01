package commentary

import (
	"testing"

	"pgregory.net/rapid"
)

// TestPipelineQueueIntegrityProperty is property P11 (refined Req 9.4):
// commentary queue integrity. For any sequence of emissions interleaved with
// whistle pause/resume transitions — one or more pause/resume cycles — once the
// whistle is finally lifted and the queue drained, every line that was emitted
// is delivered exactly once, in the exact order it was emitted, with no line
// dropped; and while the whistle is down no line is delivered.
//
// The Pipeline is synchronous (a single mutex, no goroutines), so the property
// is purely about its queue discipline. We model the pause predicate as a bool
// the test flips, drive the Pipeline through a drawn step sequence against a
// recording sink, and end in the running state so the whole queue must have
// flushed. Each emitted line carries a monotonically increasing sequence number
// baked into its fields so delivery order can be checked exactly.
//
// Validates: Requirement 9.4 (P11 Commentary queue integrity)
func TestPipelineQueueIntegrityProperty(t *testing.T) {
	// Step kinds the generator can draw.
	const (
		stepEmit = iota
		stepPause
		stepResume
	)

	rapid.Check(t, func(rt *rapid.T) {
		var paused bool
		sink := &recordingSink{}
		p := NewPipeline(sink, func() bool { return paused })

		// A short sequence of steps keeps each case fast while still covering
		// multiple cycles. Each step is drawn independently from the three
		// kinds, so the generator naturally produces: emits with no pause
		// (pass-through), a pause holding several queued lines, back-to-back
		// pauses, a resume with an empty queue (no-op), and multiple
		// pause/resume cycles.
		n := rapid.IntRange(0, 15).Draw(rt, "steps")
		kinds := make([]int, n)
		for i := range kinds {
			kinds[i] = rapid.IntRange(stepEmit, stepResume).Draw(rt, "kind")
		}

		var (
			seq     int              // next emission sequence number
			emitted []CommentaryLine // every line handed to Emit, in emission order
		)

		for _, k := range kinds {
			switch k {
			case stepEmit:
				// Bake the sequence number into Turn (and Themed/Real for
				// readability) so delivered lines are identifiable and their
				// emission order recoverable.
				l := seqLine(seq)
				emitted = append(emitted, l)
				before := len(sink.snapshot())
				p.Emit(l)
				if paused {
					// Assertion 3: while paused, an emit delivers nothing new.
					if after := len(sink.snapshot()); after != before {
						rt.Fatalf("emit while paused delivered %d new line(s): want 0", after-before)
					}
				}
				seq++
			case stepPause:
				// Snapshot before flipping; raising the whistle never delivers.
				before := len(sink.snapshot())
				paused = true
				if after := len(sink.snapshot()); after != before {
					rt.Fatalf("raising the whistle delivered %d new line(s): want 0", after-before)
				}
			case stepResume:
				paused = false
				p.Resume()
			}
		}

		// End in the RUNNING state and flush: a final Resume drains anything
		// still held so the full sequence must have been delivered.
		paused = false
		p.Resume()

		got := sink.snapshot()

		// Assertion 1: no lines dropped — same count as emitted.
		if len(got) != len(emitted) {
			rt.Fatalf("delivered %d lines, emitted %d: lines dropped or duplicated", len(got), len(emitted))
		}
		if p.Pending() != 0 {
			rt.Fatalf("queue not fully drained after final resume: Pending = %d", p.Pending())
		}

		// Assertions 1 & 2: the delivered sequence equals the emission order,
		// element by element. Because each emitted line's sequence number is
		// strictly increasing, delivered Turns must be exactly 0,1,2,... — this
		// proves both that the multiset matches (no drops/dupes) and that order
		// is preserved (held lines come out after resume, in emission order,
		// never interleaved out of order with live lines).
		for i := range got {
			if got[i].Turn != i {
				rt.Fatalf("delivery order wrong at index %d: got seq %d, want %d (full: %v)",
					i, got[i].Turn, i, turns(got))
			}
			if got[i] != emitted[i] {
				rt.Fatalf("delivered line at %d does not match emitted: got %+v want %+v",
					i, got[i], emitted[i])
			}
		}
	})
}

// seqLine builds a distinguishable line whose emission sequence number is baked
// into Turn (used for the order check) and echoed into Themed/Real so a failing
// case is readable.
func seqLine(seq int) CommentaryLine {
	themed := "line-" + itoa(seq)
	return CommentaryLine{
		Role:    RoleCaster,
		Trigger: TriggerBreach,
		Night:   1,
		Turn:    seq,
		Themed:  themed,
		Real:    "real:" + themed,
	}
}

// turns extracts the sequence numbers of delivered lines for failure messages.
func turns(lines []CommentaryLine) []int {
	out := make([]int, len(lines))
	for i, l := range lines {
		out[i] = l.Turn
	}
	return out
}

// itoa is a tiny non-negative int formatter (avoids importing strconv for one
// use in a test helper's text).
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
