package commentary

// pipeline.go — the queue-and-resume delivery for commentary (refined Req 9.4).
//
// A Pipeline sits between the Commentator (which produces lines) and whatever
// delivers them to the audience (the web layer, or a test sink). Its one job is
// the whistle rule: while the referee's whistle is down — a pause, or a pending
// ruling — every line produced is HELD in an ordered queue and NONE are
// delivered; the instant the whistle lifts, the Pipeline drains the queue in
// order, delivering ALL held lines before continuing live.
//
// # Why queue-and-resume, not coalesce
//
// The web Hub (internal/web/hub.go) also withholds while paused, but it
// COALESCES: it keeps only the single latest world-state frame, because the
// frozen view only ever needs to show the newest state and intermediate frames
// the audience never saw carry no value. Commentary is different: each line is a
// distinct utterance the audience is owed — dropping the breach call because a
// vault call came later would lose the story. So the Pipeline PRESERVES every
// line and its order. Nothing is discarded. Even lines produced DURING the pause
// (for example a line about the ruling itself) are appended to the same queue
// and delivered in sequence when play resumes.
//
// # The pause predicate
//
// The Pipeline observes a single injectable predicate, paused func() bool. In
// production this is the referee's IsPaused; in tests it is a bool a test flips.
// On every Emit the Pipeline checks the predicate: paused -> enqueue; running ->
// (first drain any queue in order, then) deliver live. A caller that wants to
// flush as soon as a ruling resolves without waiting for the next Emit calls
// Resume, which drains the queue if the predicate now reports running.
//
// # Determinism and concurrency
//
// The queue preserves insertion order exactly, so for a fixed sequence of Emits
// and pause transitions the delivered order is a deterministic function of the
// inputs. The Pipeline is safe for concurrent use (the night driver emits on one
// goroutine while the referee flips pause on another); a single mutex guards the
// queue and the sink is invoked outside the lock so a slow sink cannot wedge an
// emitter.

import "sync"

// Sink receives delivered commentary lines in order. The web layer implements
// it to push lines to connected clients; a test implements it to record them.
// A Sink must not call back into the Pipeline (it is invoked while no lock is
// held, but re-entrancy would still be surprising).
type Sink interface {
	// Deliver is called once per line, in delivery order. It must not block
	// indefinitely; the Pipeline invokes it synchronously.
	Deliver(line CommentaryLine)
}

// SinkFunc adapts a plain function to a Sink.
type SinkFunc func(CommentaryLine)

// Deliver calls f.
func (f SinkFunc) Deliver(line CommentaryLine) { f(line) }

// Pipeline enforces the whistle queue-and-resume for commentary (Req 9.4).
// Build one with NewPipeline. The zero value is not usable.
type Pipeline struct {
	// paused reports whether the whistle is currently down. Injectable so tests
	// can drive it without a real referee; wired to referee.IsPaused in
	// production. Nil means never paused (the Pipeline then always delivers
	// live).
	paused func() bool
	// sink receives delivered lines in order. Nil means deliveries are dropped
	// on the floor (a Pipeline with no sink still queues correctly, which is
	// useful in tests that read Pending directly).
	sink Sink

	mu sync.Mutex
	// queue holds lines produced while paused, in insertion order, awaiting a
	// drain on resume. It is never reordered and never coalesced.
	queue []CommentaryLine
}

// NewPipeline builds a Pipeline that delivers to sink and consults paused to
// decide whether to hold or deliver. Either argument may be nil: a nil sink
// makes deliveries no-ops (tests can still inspect the queue), and a nil paused
// predicate means the whistle is never down (every Emit delivers live).
func NewPipeline(sink Sink, paused func() bool) *Pipeline {
	return &Pipeline{paused: paused, sink: sink}
}

// SetPaused replaces the pause predicate. Useful when the referee is wired after
// the Pipeline is constructed. Safe for concurrent use.
func (p *Pipeline) SetPaused(paused func() bool) {
	p.mu.Lock()
	p.paused = paused
	p.mu.Unlock()
}

// Emit submits a line for delivery. While the whistle is down the line is
// appended to the queue and NOT delivered (Req 9.4: queue, do not discard).
// While the whistle is up (running) the Pipeline first drains any lines held
// from a prior pause — in order — then delivers this line, so a line that
// arrives after resume never jumps ahead of lines held during the pause.
//
// Emitting many lines during one pause builds the queue in order; the first
// Emit (or Resume) after the pause lifts delivers them all, then continues live.
func (p *Pipeline) Emit(line CommentaryLine) {
	p.mu.Lock()
	if p.isPausedLocked() {
		// Whistle down: hold the line in order, deliver nothing.
		p.queue = append(p.queue, line)
		p.mu.Unlock()
		return
	}
	// Running: drain anything held during the previous pause, then this line,
	// all in order. Collect under the lock, deliver outside it.
	batch := p.queue
	p.queue = nil
	batch = append(batch, line)
	sink := p.sink
	p.mu.Unlock()

	deliverAll(sink, batch)
}

// Resume delivers every line held during a pause, in order, and clears the
// queue — provided the whistle has actually lifted. The driver (or the server,
// observing the pause lift) calls it so held lines flush the moment a ruling
// resolves, without waiting for the next live Emit. If the predicate still
// reports paused, Resume flushes nothing (a premature Resume cannot leak a
// line); if the queue is empty it is a no-op. The correct order is
// resume-the-referee, then Pipeline.Resume.
func (p *Pipeline) Resume() {
	p.mu.Lock()
	if p.isPausedLocked() || len(p.queue) == 0 {
		p.mu.Unlock()
		return
	}
	batch := p.queue
	p.queue = nil
	sink := p.sink
	p.mu.Unlock()

	deliverAll(sink, batch)
}

// Pending returns the number of lines currently held in the queue (awaiting a
// drain on resume). Tests and a UI badge read it; it never delivers.
func (p *Pipeline) Pending() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queue)
}

// isPausedLocked reports whether the whistle is down. The caller must hold p.mu.
func (p *Pipeline) isPausedLocked() bool {
	return p.paused != nil && p.paused()
}

// deliverAll pushes a batch of lines to the sink in order. It is called with no
// lock held so a slow sink cannot block emitters. A nil sink drops the batch.
func deliverAll(sink Sink, batch []CommentaryLine) {
	if sink == nil {
		return
	}
	for _, line := range batch {
		sink.Deliver(line)
	}
}
