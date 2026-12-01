// Package web is the top of the Ward & Wraith stack: the server-rendered HTTP
// UI that shows a night in progress. It renders Localhost Manor's floor plan
// with fog of war, Blue's flashlight (revealed rooms), Red positions and
// breached rooms (Requirement 8.1), using Go html/template for the page shell
// and a plain Canvas 2D script (vanilla JS, no framework) for the manor view,
// per the tech steering.
//
// # What this task (13.1) ships
//
//   - The Server type, its New constructor and Handler, with the route table.
//   - GET /            the manor view page (server-rendered).
//   - GET /static/...  the embedded CSS/JS assets.
//   - GET /state       the current RenderState as JSON (the data the canvas
//     draws from; also the shape task 13.2's SSE stream will push).
//
// # Seams left for later Web UI tasks
//
// The route table below registers placeholder handlers for the endpoints the
// next two tasks own, so they slot in without restructuring:
//
//   - GET  /events          (task 13.2) Server-Sent Events live stream. Today a
//     501 stub; 13.2 swaps in the real SSE handler that re-pushes RenderState
//     as the GM advances, honouring the whistle freeze.
//   - POST /referee/{action}(task 13.2) htmx referee controls (pause/resume,
//     veto, approve, ruling). Today a 501 stub.
//   - GET  /elo             (task 13.3) the per-team Elo chart data/fragment.
//     Today a 501 stub.
//
// # Dependency direction
//
// web sits at the top of the stack: it may import arena, manor, gm, ledger,
// referee, evolve and night. No engine package imports web. The embedded
// templates and static assets make the single binary self-contained (tech
// steering: "single static binary is the goal").
package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"

	"ward-and-wraith/internal/evolve"
	"ward-and-wraith/internal/referee"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

// StateProvider supplies the manor RenderState the server draws. It is the seam
// between the web layer and whatever is producing world state: for this task a
// static sample (sampleProvider); for task 13.2 a live provider backed by the
// running GM. Keeping it an interface means the SSE work can push live state
// without touching the page-rendering or route code.
type StateProvider interface {
	// State returns the current manor render state and its header meta. It is
	// called on every page load and /state request.
	State() RenderState
}

// StateFunc adapts a plain function to a StateProvider.
type StateFunc func() RenderState

// State satisfies StateProvider.
func (f StateFunc) State() RenderState { return f() }

// sampleProvider is the default StateProvider for task 13.1: it renders the
// fixed scripted sample manor so the page shows a believable floor plan before
// live updates (task 13.2) are wired.
type sampleProvider struct{}

func (sampleProvider) State() RenderState {
	return RenderFromSnapshot(SampleState(), SampleMeta())
}

// Server is the Ward & Wraith web UI. Build it with New and mount Handler on an
// http.Server (or hand it to httptest in tests). A Server is safe to reuse
// across requests: it holds only read-only parsed templates, the embedded asset
// filesystem and a StateProvider.
type Server struct {
	tmpl     *template.Template
	static   http.Handler
	provider StateProvider

	// hub fans live RenderState out to connected SSE clients and enforces the
	// whistle freeze (task 13.2). Always non-nil after New; a Server with no
	// live driver simply has a hub nobody publishes to. The night driver (task
	// 15) obtains it via Hub and calls Publish as the world advances.
	hub *Hub

	// referee is the human control surface the /referee/{action} routes drive
	// and the SSE stream observes for the pause state (task 13.2). It may be nil
	// when no referee is wired (e.g. the static sample page): the control routes
	// then report 503 and the stream never considers itself paused.
	referee *referee.Referee

	// elo is the per-team Elo chart data source the /elo route serves and the
	// standings panel draws (task 13.3, Req 8.3). Always non-nil after New: the
	// default is a static sample source so the page renders a believable
	// two-line chart offline; the serve command swaps in a store-backed source
	// via WithEloSource/WithEloStore.
	elo EloSource

	// feed holds delivered commentary lines served at GET /commentary.
	feed *Feed

	// demo is the optional Start Demo control (nil when not wired).
	demo DemoControl
}

// DemoControl lets the web UI start the demo season. The serve driver
// implements it; web only sees this interface (web never imports season).
type DemoControl interface {
	// StartDemo starts a season and reports true, or reports false (starting
	// nothing) when a season is already running. It must be safe for
	// concurrent callers: at most one season ever runs.
	StartDemo() (started bool)
	// DemoRunning reports whether a season is currently running.
	DemoRunning() bool
}

// WithDemoControl wires the Start Demo button: POST /demo/start calls
// StartDemo, and the page and SSE stream report DemoRunning. Without it the
// route answers 503 and the button is not rendered.
func WithDemoControl(d DemoControl) Option {
	return func(s *Server) { s.demo = d }
}

// demoRunning reports whether a season is running (false with no control).
func (s *Server) demoRunning() bool {
	return s.demo != nil && s.demo.DemoRunning()
}

// handleDemoStart serves POST /demo/start: 202 when a season was started, 409
// when one is already running, 405 for non-POST, 503 with no control wired.
func (s *Server) handleDemoStart(w http.ResponseWriter, r *http.Request) {
	if s.demo == nil {
		http.Error(w, "web: no demo control wired", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "web: demo start requires POST", http.StatusMethodNotAllowed)
		return
	}
	if !s.demo.StartDemo() {
		http.Error(w, "web: a season is already running", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// Option configures a Server at construction.
type Option func(*Server)

// WithStateProvider overrides the default static sample provider with a live
// one. Task 13.2 uses this to feed the page (and the SSE stream) from the
// running GM.
func WithStateProvider(p StateProvider) Option {
	return func(s *Server) {
		if p != nil {
			s.provider = p
		}
	}
}

// WithReferee wires the human control surface the /referee/{action} routes
// drive and the SSE stream observes for the pause state (Req 8.4). It also wires
// the referee's IsPaused into the Hub as its pause predicate, so a Publish is
// withheld while the whistle is down. Without it the control routes answer 503
// and the stream is never paused.
func WithReferee(ref *referee.Referee) Option {
	return func(s *Server) {
		s.referee = ref
	}
}

// WithEloSource overrides the default static sample Elo source with a live one.
// The serve command (or a test) uses this to feed the standings chart from
// recorded ratings. Passing nil keeps the default sample source, so the page
// always renders a believable chart (Req 8.3).
func WithEloSource(e EloSource) Option {
	return func(s *Server) {
		if e != nil {
			s.elo = e
		}
	}
}

// WithEloStore is a convenience over WithEloSource that wires an evolve.EloStore
// directly: the server then projects the store's History(red)/History(blue) into
// the chart on every /elo request, reflecting matches as they are recorded.
// Passing nil keeps the default sample source.
func WithEloStore(store *evolve.EloStore) Option {
	return func(s *Server) {
		if store != nil {
			s.elo = storeEloSource{store: store}
		}
	}
}

// WithHub overrides the Hub the server fans SSE updates through. The default is
// a fresh empty Hub, which is almost always what callers want; this option
// exists so a driver that constructs the Hub first (to start publishing before
// the server is built) can share it. Passing nil keeps the default.
func WithHub(h *Hub) Option {
	return func(s *Server) {
		if h != nil {
			s.hub = h
		}
	}
}

// New builds a Server. It parses the embedded page templates and prepares the
// embedded static asset handler. By default the manor view renders the static
// sample state; pass WithStateProvider to drive it from live world state.
func New(opts ...Option) (*Server, error) {
	tmpl, err := template.ParseFS(templateFS, "templates/*.tmpl")
	if err != nil {
		return nil, fmt.Errorf("web: parse templates: %w", err)
	}

	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("web: static sub-fs: %w", err)
	}

	s := &Server{
		tmpl:     tmpl,
		static:   http.StripPrefix("/static/", http.FileServer(http.FS(sub))),
		provider: sampleProvider{},
		hub:      NewHub(),
		elo:      sampleEloSource{},
		feed:     NewFeed(),
	}
	for _, opt := range opts {
		opt(s)
	}

	// If a referee was wired, teach the Hub to observe its pause state so a
	// Publish is withheld while the whistle is down (Req 8.4). Done after
	// options so WithReferee and WithHub in any order end up consistent.
	if s.referee != nil {
		s.hub.SetPauseFunc(s.referee.IsPaused)
	}
	return s, nil
}

// Hub returns the live-state fan-out the SSE stream reads from. The night driver
// (task 15) calls Publish on it as the world advances, and Resume when the
// referee resumes the night. It is never nil after New.
func (s *Server) Hub() *Hub { return s.hub }

// Handler returns the fully-wired http.Handler for the web UI: the route table
// with every endpoint registered. Mount it directly on an http.Server.
func (s *Server) Handler() http.Handler {
	return s.Routes()
}

// Routes builds and returns the route multiplexer. It is exported so tests (and
// task 13.2/13.3) can mount the exact same routing the binary uses.
func (s *Server) Routes() *http.ServeMux {
	mux := http.NewServeMux()

	// --- shipped in task 13.1 -------------------------------------------------
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/state", s.handleState)
	mux.Handle("/static/", s.static)

	// --- shipped in task 13.2 (SSE + htmx referee controls) -------------------
	// GET /events: the live Server-Sent Events stream. Streams RenderState as
	// the GM advances and withholds events while the referee's whistle has
	// paused the night (Req 8.2, 8.4).
	mux.HandleFunc("/events", s.handleEvents)
	// POST /referee/{action}: referee controls (pause, resume, veto, approve,
	// ruling). Wired to the referee surface; they stay reachable even while the
	// stream is paused so the human can issue a ruling (Req 8.4).
	mux.HandleFunc("/referee/", s.handleReferee)
	// POST /demo/start: the Start Demo button (task 23).
	mux.HandleFunc("/demo/start", s.handleDemoStart)

	// --- shipped in task 13.3 (Elo chart) -------------------------------------
	// GET /elo: per-team Elo history for the standings chart. Serves the
	// EloChart projection as JSON, the data static/elo.js fetches and draws as a
	// two-line (Red vs Blue) rating graph (Req 8.3).
	mux.HandleFunc("/elo", s.handleElo)

	// GET /commentary?after=N: delivered narrator/caster lines newer than N.
	// Lines held during a whistle appear here only after the ruling (Req 9.4).
	mux.HandleFunc("/commentary", s.handleCommentary)

	return mux
}

// indexData is the template payload for the manor view page. State is marshalled
// to JSON and embedded in the page so the canvas script draws from it on load
// with no extra round-trip.
type indexData struct {
	Title     string
	State     RenderState
	StateJSON template.JS
	Floors    []string
	// Elo is the current standings and EloJSON its marshalled form, embedded in
	// the page so elo.js draws the chart on load with no extra round-trip (the
	// same inline-then-live pattern the manor state uses).
	Elo     EloChart
	EloJSON template.JS
	// HasDemo is true when a Start Demo control is wired; DemoRunning is its
	// state at render time (the button renders disabled while running).
	HasDemo     bool
	DemoRunning bool
}

// handleIndex renders the manor view page. Only the root path is served here;
// any unknown path falls through to a 404 so stray requests do not render the
// home page.
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	st := s.provider.State()
	raw, err := json.Marshal(st)
	if err != nil {
		http.Error(w, "web: encode state", http.StatusInternalServerError)
		return
	}

	chart := s.elo.Standings()
	eloRaw, err := json.Marshal(chart)
	if err != nil {
		http.Error(w, "web: encode elo", http.StatusInternalServerError)
		return
	}

	data := indexData{
		Title:     "Ward & Wraith — Localhost Manor",
		State:     st,
		StateJSON: template.JS(raw),
		Floors:    FloorOrder,
		Elo:       chart,
		EloJSON:   template.JS(eloRaw),

		HasDemo:     s.demo != nil,
		DemoRunning: s.demoRunning(),
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, "manor.html.tmpl", data); err != nil {
		http.Error(w, "web: render page", http.StatusInternalServerError)
		return
	}
}

// handleState returns the current RenderState as JSON. The canvas re-reads this
// on demand, and task 13.2's SSE stream pushes the same shape, so the client
// draw path is identical whether the state arrives inline, by fetch, or over
// the event stream.
func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(s.provider.State()); err != nil {
		http.Error(w, "web: encode state", http.StatusInternalServerError)
	}
}
