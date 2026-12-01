package web

// live.go — the SSE live stream and the htmx referee control routes (task 13.2).
//
// This file fills the two seams task 13.1 left as 501 stubs:
//
//   - GET  /events           a real Server-Sent Events stream that pushes the
//     live RenderState to the browser as the GM advances, honouring the whistle
//     freeze (Req 8.2, 8.4).
//   - POST /referee/{action} referee controls (pause, resume, veto, approve,
//     ruling) that drive the referee controller and stay reachable while the
//     stream is paused so the human can issue a ruling (Req 8.4).
//
// # The SSE payload envelope
//
// The browser's window.renderManor(state) draws a RenderState. But the client
// also needs to know when the whistle is down so it can show the "WHISTLE —
// paused" banner. Rather than pollute RenderState (a pure map projection) with
// a transient control flag, the stream sends a small envelope:
//
//	{ "state": <RenderState>, "paused": <bool>, "whistlePending": <bool> }
//
// as the JSON after each SSE `data:`. The client reads .state for the map and
// .paused/.whistlePending for the banner. While the whistle is down the Hub
// withholds state frames entirely (so no envelope with a new map arrives), but
// the handler also emits a one-off "paused" envelope (state omitted) the instant
// it observes the pause, so the banner appears immediately even though no map
// frame follows. On resume the Hub flushes the held state and the banner clears.
//
// # Heartbeats
//
// To keep intermediaries from closing an idle connection while the night is
// paused, the handler sends an SSE comment heartbeat (": ping\n\n") on a timer.
// Comments are not data events, so a heartbeat never pushes a map frame — the
// view stays frozen while paused, exactly as Req 8.4 requires. The heartbeat
// timer is UI plumbing in the web layer, not the deterministic engine clock.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"ward-and-wraith/internal/referee"
)

// heartbeatInterval is how often the SSE handler sends a comment ping to keep
// the connection alive. It is a web-layer cosmetic timer, unrelated to engine
// determinism.
const heartbeatInterval = 15 * time.Second

// pauseCheckInterval is how often the SSE handler re-reads the referee's pause
// state so the whistle banner appears (and clears) promptly. While the whistle
// is down the GM is blocked and no frames arrive, so without this poll the
// banner would wait for the next heartbeat. Web-layer UI timing only.
const pauseCheckInterval = 250 * time.Millisecond

// sseEnvelope is the JSON shape written after each SSE `data:`. It wraps the
// RenderState the canvas draws with the transient pause flags the client uses
// to show the whistle banner, keeping control state out of RenderState itself.
type sseEnvelope struct {
	// State is the manor render state. It is omitted on a pure pause
	// notification (where only the flags matter and no new map frame exists).
	State *RenderState `json:"state,omitempty"`
	// Paused is true while the referee's whistle is down (explicit pause or a
	// pending whistle). The client shows the paused banner while true.
	Paused bool `json:"paused"`
	// WhistlePending is true specifically when a novel move awaits a ruling, so
	// the client can distinguish a plain pause from a whistle awaiting a call.
	WhistlePending bool `json:"whistlePending"`
	// DemoRunning is true while a season is running; the client disables the
	// Start Demo button while true.
	DemoRunning bool `json:"demoRunning"`
}

// handleEvents is the SSE live stream. It subscribes to the Hub and writes each
// published RenderState as an SSE `data:` envelope, respecting client disconnect
// via the request context and the whistle freeze via the Hub and referee.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		// Without flushing we cannot stream; refuse rather than buffer forever.
		http.Error(w, "web: streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // ask proxies not to buffer SSE

	ctx := r.Context()

	states, unsubscribe := s.hub.Subscribe()
	defer unsubscribe()

	// Send the current state immediately so a client that connects mid-night
	// paints at once instead of waiting for the next Publish. If the whistle is
	// already down we send a paused envelope (no map) so the banner shows.
	if s.paused() {
		s.writeEnvelope(w, flusher, sseEnvelope{Paused: true, WhistlePending: s.whistlePending()})
	} else {
		st := s.provider.State()
		s.writeEnvelope(w, flusher, sseEnvelope{State: &st, Paused: false})
	}

	heartbeat := time.NewTicker(heartbeatInterval)
	defer heartbeat.Stop()
	pauseCheck := time.NewTicker(pauseCheckInterval)
	defer pauseCheck.Stop()

	// wasPaused tracks the last pause state we told the client about, so we emit
	// a one-off paused envelope on the transition into pause (the Hub withholds
	// map frames while paused, so without this the banner would never appear).
	wasPaused := s.paused()
	// wasRunning does the same for the demo-running flag (Start Demo button).
	wasRunning := s.demoRunning()

	for {
		select {
		case <-ctx.Done():
			// Client disconnected (or server shutting down): stop streaming.
			return

		case st, ok := <-states:
			if !ok {
				// Hub closed our subscription (server teardown).
				return
			}
			// A delivered state means the whistle is up (the Hub withholds while
			// paused and flushes on resume), so paused is false here.
			stCopy := st
			s.writeEnvelope(w, flusher, sseEnvelope{State: &stCopy, Paused: false})
			wasPaused = false

		case <-pauseCheck.C:
			// Re-check pause state so a pause that began between frames raises
			// the banner promptly, and a resume with no new state clears it.
			paused := s.paused()
			if running := s.demoRunning(); running != wasRunning {
				wasRunning = running
				s.writeEnvelope(w, flusher, sseEnvelope{Paused: paused, WhistlePending: s.whistlePending()})
				wasPaused = paused
				continue
			}
			if paused != wasPaused {
				s.writeEnvelope(w, flusher, sseEnvelope{
					Paused:         paused,
					WhistlePending: s.whistlePending(),
				})
				wasPaused = paused
			}

		case <-heartbeat.C:
			// Keep-alive comment so idle intermediaries keep the stream open.
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// writeEnvelope marshals an sseEnvelope and writes it as a single SSE data
// event, then flushes. A marshal or write error ends the stream (the handler
// returns on the next loop via the client context, or the caller ignores the
// best-effort initial write). Errors are swallowed here because an SSE handler's
// only recourse on a broken pipe is to stop, which the read loop handles.
func (s *Server) writeEnvelope(w http.ResponseWriter, flusher http.Flusher, env sseEnvelope) {
	env.DemoRunning = s.demoRunning()
	raw, err := json.Marshal(env)
	if err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
		return
	}
	flusher.Flush()
}

// paused reports whether the whistle is currently down, consulting the wired
// referee. With no referee wired the stream is never paused.
func (s *Server) paused() bool {
	if s.referee == nil {
		return false
	}
	return s.referee.IsPaused()
}

// whistlePending reports whether a novel move awaits a ruling, consulting the
// wired referee. With no referee wired no whistle is ever pending.
func (s *Server) whistlePending() bool {
	if s.referee == nil {
		return false
	}
	return s.referee.WhistlePending()
}

// handleReferee maps POST /referee/{action} to the referee controller. The
// action is the path segment after /referee/. These endpoints stay reachable
// while the stream is paused — they are what lift the pause (Req 8.4). Unknown
// actions are a 404; a GET (or any non-POST) is 405.
//
// Responses are deliberately tiny so an htmx-or-fetch caller can swap or ignore
// them: a 204 No Content on success, or a short text/plain error with the right
// status. The client re-reads live state from the SSE stream, so no body is
// needed to update the view.
func (s *Server) handleReferee(w http.ResponseWriter, r *http.Request) {
	if s.referee == nil {
		http.Error(w, "web: no referee wired", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "web: referee controls require POST", http.StatusMethodNotAllowed)
		return
	}

	action := strings.TrimPrefix(r.URL.Path, "/referee/")
	action = strings.Trim(action, "/")

	if err := s.dispatchReferee(action, r); err != nil {
		switch {
		case errors.Is(err, errUnknownAction):
			http.Error(w, "web: unknown referee action: "+action, http.StatusNotFound)
		case errors.Is(err, errBadRequest):
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}

	// On a successful resume or ruling the night may now be running again; flush
	// any state the Hub held during the pause so connected clients catch up at
	// once rather than waiting for the next Publish.
	if action == "resume" || strings.HasPrefix(action, "ruling") {
		s.hub.Resume()
	}

	w.WriteHeader(http.StatusNoContent)
}

// errUnknownAction and errBadRequest let dispatchReferee signal the HTTP layer
// how to map a failure to a status code without the dispatcher knowing about
// HTTP.
var (
	errUnknownAction = errors.New("unknown referee action")
	errBadRequest    = errors.New("bad referee request")
)

// dispatchReferee routes one action name to the matching referee method. The
// action vocabulary mirrors referee.Action plus the two ruling spellings the UI
// uses:
//
//	pause           -> Pause()
//	resume          -> Resume()
//	veto            -> Veto(promotion from form/query)
//	approve         -> Approve(subject from form/query)
//	ruling/legal    -> Ruling(true)
//	ruling/illegal  -> Ruling(false)
//	ruling          -> Ruling(legal from "legal" form/query param)
//
// Unknown actions return errUnknownAction so the handler can answer 404.
func (s *Server) dispatchReferee(action string, r *http.Request) error {
	switch action {
	case "pause":
		return s.referee.Pause()
	case "resume":
		return s.referee.Resume()
	case "approve":
		return s.referee.Approve(formValue(r, "subject"))
	case "veto":
		return s.referee.Veto(promotionFromRequest(r))
	case "ruling/legal":
		return s.referee.Ruling(true)
	case "ruling/illegal":
		return s.referee.Ruling(false)
	case "ruling":
		switch strings.ToLower(formValue(r, "legal")) {
		case "true", "legal", "1", "yes":
			return s.referee.Ruling(true)
		case "false", "illegal", "0", "no":
			return s.referee.Ruling(false)
		default:
			return fmt.Errorf("%w: ruling needs a legal=true|false param", errBadRequest)
		}
	default:
		return errUnknownAction
	}
}

// promotionFromRequest builds a referee.Promotion from form/query params. A veto
// identifies which promotion to reverse by team and from/to version; the UI
// supplies them from the gate result it is showing. Missing numeric params
// default to zero, which is harmless — the veto is still recorded, just against
// a zero-versioned promotion.
func promotionFromRequest(r *http.Request) referee.Promotion {
	return referee.Promotion{
		Team:        teamFromString(formValue(r, "team")),
		FromVersion: atoiDefault(formValue(r, "from"), 0),
		ToVersion:   atoiDefault(formValue(r, "to"), 0),
	}
}

// formValue reads a value from the POST form first, then the query string, so a
// control can send either an htmx form body or a query param. It parses the form
// lazily (ParseForm is idempotent and cheap).
func formValue(r *http.Request, key string) string {
	_ = r.ParseForm()
	return r.Form.Get(key)
}
