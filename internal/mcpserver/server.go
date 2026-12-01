package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
)

// JSON-RPC 2.0 / MCP error codes. The first four are the standard JSON-RPC
// codes; the last is an MCP-specific application code we use to surface a
// tool-set closure violation to a caller.
const (
	errParse          = -32700
	errInvalidRequest = -32600
	errMethodNotFound = -32601
	errInvalidParams  = -32602
	errInternal       = -32603
	// errNightInvalid is an application error reported once the night has been
	// marked invalid by a tool-set closure violation (Req 3.4). Every further
	// request is answered with this code.
	errNightInvalid = -32010
)

// protocolVersion is the MCP protocol revision this server advertises in the
// initialize result. It is a fixed string; nothing here reads the wall clock.
const protocolVersion = "2024-11-05"

// serverName and serverVersion identify this server to an MCP client.
const (
	serverName    = "ward-and-wraith-arena"
	serverVersion = "0.1.0"
)

// Server is the MCP front door to one night's Arena. It owns the tool set, the
// Arena world moves are resolved against, the acting agent identity, and an
// optional ledger to which it records an InvalidNight event on a tool-set
// closure violation.
//
// A Server is safe for sequential use over a single stdio transport (the MCP
// model: one client, one request at a time). The mutex guards the world and the
// invalid flag so a future concurrent transport cannot interleave move
// resolution; it does not introduce nondeterminism because move ordering is
// still exactly the order the client sends calls.
type Server struct {
	mu sync.Mutex

	tools *ToolSet
	world *arena.World

	// actor is the agent whose turns the tool calls drive. MCP tool calls do not
	// name an actor, so the server binds one at construction (the external agent
	// it is acting on behalf of).
	actor arena.AgentID

	// ledger, when non-nil, receives a KindInvalidNight event if the tool set is
	// ever found non-canonical. night tags that event.
	ledger *ledger.Store
	night  int

	// invalid latches true once a tool-set closure violation has been recorded.
	// Every subsequent request is refused; the night outcome is invalid.
	invalid bool
}

// Options configures a Server.
type Options struct {
	// World is the Arena the tool calls resolve against. Required.
	World *arena.World
	// Actor is the agent the tool calls act as. Required: an MCP tool call does
	// not carry an actor, so the server must be told which agent it drives.
	Actor arena.AgentID
	// Tools is the registered tool set. When nil, the canonical five are used.
	// Supplying a ToolSet with a sixth tool is how a test drives the Req 3.4
	// closure violation through the full server path.
	Tools *ToolSet
	// Ledger, when non-nil, receives a KindInvalidNight event on a closure
	// violation. Optional: a ledger-less server still refuses to serve on a
	// violation, it just cannot record the event.
	Ledger *ledger.Store
	// Night tags the InvalidNight event. Optional.
	Night int
}

// New builds a Server and runs the startup (static) tool-set validation
// required by Req 3.4. If the supplied tool set is not exactly the canonical
// five, New records an InvalidNight event (when a ledger is wired), marks the
// server invalid, and returns a wrapped ErrToolSetViolation so the caller halts
// rather than serving an out-of-spec tool surface.
func New(opts Options) (*Server, error) {
	if opts.World == nil {
		return nil, errors.New("mcpserver: nil world")
	}
	if opts.Actor == "" {
		return nil, errors.New("mcpserver: empty actor id")
	}
	tools := opts.Tools
	if tools == nil {
		tools = NewToolSet()
	}
	s := &Server{
		tools:  tools,
		world:  opts.World,
		actor:  opts.Actor,
		ledger: opts.Ledger,
		night:  opts.Night,
	}
	if err := s.enforceClosure(); err != nil {
		return s, err
	}
	return s, nil
}

// enforceClosure runs the tool-set closure check (Req 3.4). On a violation it
// marks the night invalid, appends a KindInvalidNight ledger event when a ledger
// is available, and returns the wrapped ErrToolSetViolation. On success it
// returns nil and leaves the server servable. It is called at construction and
// again before any dynamic re-registration via Reregister.
func (s *Server) enforceClosure() error {
	if err := s.tools.Validate(); err != nil {
		s.invalid = true
		if ledgerErr := s.recordInvalidNight(err); ledgerErr != nil {
			return fmt.Errorf("%w (and recording it failed: %v)", err, ledgerErr)
		}
		return err
	}
	return nil
}

// recordInvalidNight appends a KindInvalidNight event describing the tool-set
// closure violation. The body is measured from the registered tool names (not
// from any agent text), so the evidence tag is EvidenceMeasured. A nil ledger is
// a no-op: a ledger-less server still refuses to serve, it just cannot record.
func (s *Server) recordInvalidNight(cause error) error {
	if s.ledger == nil {
		return nil
	}
	body, err := json.Marshal(map[string]any{
		"reason":          "mcp-tool-set-closure-violated",
		"registered":      s.tools.Names(),
		"allowed":         canonicalTools,
		"detail":          cause.Error(),
		"outcome_invalid": true,
	})
	if err != nil {
		return fmt.Errorf("mcpserver: marshal invalid-night body: %w", err)
	}
	_, err = s.ledger.Append(ledger.Event{
		Night:    s.night,
		Actor:    "gm",
		Kind:     ledger.KindInvalidNight,
		Body:     body,
		Evidence: ledger.EvidenceMeasured,
	})
	if err != nil {
		return fmt.Errorf("mcpserver: append invalid-night event: %w", err)
	}
	return nil
}

// Reregister replaces the server's tool set and re-runs the closure check. It is
// the dynamic-registration path Req 3.4 requires: if a caller swaps in a tool
// set containing a sixth tool at runtime, the night is marked invalid and the
// server stops serving, exactly as at startup.
func (s *Server) Reregister(ts *ToolSet) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ts == nil {
		return errors.New("mcpserver: nil tool set")
	}
	s.tools = ts
	return s.enforceClosure()
}

// Invalid reports whether the night has been marked invalid by a tool-set
// closure violation.
func (s *Server) Invalid() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.invalid
}

// ToolNames returns the currently advertised tool names in canonical-then-sorted
// order. Exposed for tests and introspection.
func (s *Server) ToolNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.tools.Tools()))
	for _, t := range s.tools.Tools() {
		names = append(names, t.Name)
	}
	return names
}
