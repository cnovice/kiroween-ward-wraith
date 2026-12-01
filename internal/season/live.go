package season

// live.go replays a single recorded night's moves onto a publisher (such as the
// web Hub), one frame per move. `wraith serve` no longer uses it: serve plays
// the season live (serve.go). DriveNight remains a utility for replaying a
// recorded night from a ledger. It rebuilds the night from the plain manor map,
// so it does not reproduce Blue's dusk wards on tuned demo nights.
//
// # Why replay a recorded night rather than tap the GM live
//
// The GM's RunNight is one atomic call with no per-turn callback (by design: a
// night is a single deterministic unit). To animate a night we therefore replay
// its recorded KindMove events against a fresh World, publishing a RenderState
// after each applied move. This reuses the exact deterministic ledger the demo
// already wrote, so what the viewer watches is precisely the night that
// happened — no second, divergent simulation. It also means the animation is
// reproducible: the same ledger always produces the same sequence of frames.
//
// # Offline and safe
//
// The driver reads a ledger and rebuilds an in-memory arena.World; it opens no
// socket and runs no agent code (Req 10.2). It uses no LLM at all — the moves
// are already recorded — so it needs no credentials (Req 10.1).
//
// # Pacing
//
// The driver sleeps a short, configurable interval between frames purely so a
// human can watch the night unfold; this is UI pacing in the top layer, not the
// engine clock, and it never feeds back into any state. The whistle freeze is
// honoured for free: the Hub withholds frames while the referee's pause
// predicate is down and flushes the latest on resume (see web.Hub).

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/crew"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/replay"
	"ward-and-wraith/internal/web"
)

// DefaultFrameInterval is the pacing between published frames in the live
// driver. It is UI plumbing, not engine timing.
const DefaultFrameInterval = 600 * time.Millisecond

// LivePublisher is the subset of *web.Hub the driver needs: publish a frame.
// Taking an interface keeps the driver testable with a fake hub.
type LivePublisher interface {
	Publish(web.RenderState)
}

// DriveNight replays night n from store onto pub, publishing one RenderState per
// applied move so a watching browser sees the manor change turn by turn. It
// rebuilds a fresh manor World for the night's recorded seed, then applies each
// recorded KindMove in Seq order, publishing a neutral spectator render after
// each. It returns when the night's moves are exhausted or ctx is cancelled.
//
// interval paces the frames for human viewing; pass 0 for DefaultFrameInterval.
// theme labels the frames' header. The driver is deterministic in what it
// publishes (the recorded moves in order); only the wall-clock pacing varies.
func DriveNight(ctx context.Context, store *ledger.Store, pub LivePublisher, n int, theme string, interval time.Duration) error {
	if store == nil {
		return fmt.Errorf("season: drive night: nil store")
	}
	if pub == nil {
		return fmt.Errorf("season: drive night: nil publisher")
	}
	if interval <= 0 {
		interval = DefaultFrameInterval
	}

	seed, moves, err := nightMoves(store, n)
	if err != nil {
		return err
	}

	// Rebuild the exact initial World for the night from the recorded seed, the
	// same way replay does. This is the world the recorded moves were produced
	// against, so applying them reproduces the night.
	nodes, vulns := manor.Map()
	world, err := arena.NewWorld(seed, nodes, crew.StartingActors(manor.NodePorch, manor.NodeServerRoom), vulns)
	if err != nil {
		return fmt.Errorf("season: drive night %d: build world: %w", n, err)
	}

	// Opening frame: the manor before anyone moves.
	publishFrame(pub, world, n, 0, theme)

	for i, mv := range moves {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
		// Apply deterministically; a recorded move that the arena now rejects
		// (it won't, since it was accepted when recorded) simply leaves the
		// world unchanged, exactly as replay tolerates.
		_, _ = world.Apply(mv.Move())
		publishFrame(pub, world, n, i+1, theme)
	}
	return nil
}

// publishFrame snapshots the world and publishes a spectator RenderState with
// the given night/turn/theme header. turn is the 1-based count of moves applied
// so far (0 for the opening frame).
func publishFrame(pub LivePublisher, world *arena.World, night, turn int, theme string) {
	snap := world.Snapshot()
	pub.Publish(web.RenderFromSnapshot(snap, web.RenderMeta{Night: night, Turn: turn, Theme: theme}))
}

// nightMoves reads the recorded seed and the ordered list of applied moves for
// night n from the ledger. The seed comes from the night's NightStarted event;
// the moves come from its KindMove events in Seq order. A night with no
// NightStarted event is an error (there is nothing to rebuild from).
func nightMoves(store *ledger.Store, n int) (seed int64, moves []replay.MoveBody, err error) {
	events, err := store.All()
	if err != nil {
		return 0, nil, fmt.Errorf("season: drive night %d: read ledger: %w", n, err)
	}
	haveSeed := false
	for _, e := range events {
		if e.Night != n {
			continue
		}
		switch e.Kind {
		case ledger.KindNightStarted:
			var nb replay.NightStartedBody
			if err := decodeBody(e.Body, &nb); err != nil {
				return 0, nil, fmt.Errorf("season: drive night %d: night_started: %w", n, err)
			}
			seed = nb.Seed
			haveSeed = true
		case ledger.KindMove:
			var mb replay.MoveBody
			if err := decodeBody(e.Body, &mb); err != nil {
				return 0, nil, fmt.Errorf("season: drive night %d: move seq=%d: %w", n, e.Seq, err)
			}
			moves = append(moves, mb)
		}
	}
	if !haveSeed {
		return 0, nil, fmt.Errorf("season: drive night %d: no night_started event", n)
	}
	return seed, moves, nil
}

// decodeBody unmarshals a ledger event body into v, treating an empty body as
// JSON null so the zero value decodes cleanly rather than erroring.
func decodeBody(body json.RawMessage, v any) error {
	if len(body) == 0 {
		body = json.RawMessage("null")
	}
	return json.Unmarshal(body, v)
}
