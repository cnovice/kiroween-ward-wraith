package mcpserver

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"ward-and-wraith/internal/arena"
)

// request is a decoded JSON-RPC 2.0 request. Per the spec, a request without an
// ID is a notification and expects no response. We keep ID as a RawMessage so it
// round-trips unchanged (JSON-RPC allows string, number or null ids).
type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// response is a JSON-RPC 2.0 response. Exactly one of Result or Error is set.
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcError is the JSON-RPC 2.0 error object.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message) }

// Serve runs the JSON-RPC 2.0 stdio loop: it reads newline-delimited JSON
// requests from r, dispatches each, and writes the response (if any) to w. It
// returns when r reaches EOF, or on an unrecoverable write error. A malformed
// line produces a JSON-RPC parse-error response and the loop continues — a bad
// request never crashes the server (the engine never panics on input).
//
// Serve is the primary MCP transport. The dev/control channel reads stdin and
// writes stdout; it opens no simulated-vulnerability ports (Req 10.2).
func (s *Server) Serve(r io.Reader, w io.Writer) error {
	br := bufio.NewReader(r)
	enc := json.NewEncoder(w)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if resp, write := s.dispatchLine(line); write {
				if encErr := enc.Encode(resp); encErr != nil {
					return fmt.Errorf("mcpserver: write response: %w", encErr)
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("mcpserver: read request: %w", err)
		}
	}
}

// dispatchLine decodes one line and routes it, returning the response to write
// and whether to write it (notifications and blank lines produce no response).
// It never panics: a decode failure yields a parse-error response.
func (s *Server) dispatchLine(line []byte) (response, bool) {
	trimmed := trimSpace(line)
	if len(trimmed) == 0 {
		return response{}, false
	}
	var req request
	if err := json.Unmarshal(trimmed, &req); err != nil {
		return errorResponse(nil, errParse, "parse error: "+err.Error()), true
	}
	return s.Handle(req)
}

// Handle dispatches a single decoded request and returns the response plus
// whether it should be written. Exported so tests can drive the server without
// going through the stdio framing.
//
// A request with no ID is a JSON-RPC notification: it is processed for effect
// but no response is written. A request naming an unknown method gets a
// method-not-found error. Once the night has been marked invalid (Req 3.4),
// every id-bearing request is answered with the night-invalid error and no
// Arena move is resolved.
func (s *Server) Handle(req request) (response, bool) {
	isNotification := len(req.ID) == 0
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		if isNotification {
			return response{}, false
		}
		return errorResponse(req.ID, errInvalidRequest, "jsonrpc version must be \"2.0\""), true
	}

	s.mu.Lock()
	invalid := s.invalid
	s.mu.Unlock()
	if invalid && req.Method != "initialize" {
		if isNotification {
			return response{}, false
		}
		return errorResponse(req.ID, errNightInvalid,
			"night outcome invalid: MCP tool-set closure violated (Req 3.4)"), true
	}

	switch req.Method {
	case "initialize":
		if isNotification {
			return response{}, false
		}
		return s.handleInitialize(req), true
	case "notifications/initialized", "initialized":
		// Client acknowledgement; no response.
		return response{}, false
	case "ping":
		if isNotification {
			return response{}, false
		}
		return okResponse(req.ID, map[string]any{}), true
	case "tools/list":
		if isNotification {
			return response{}, false
		}
		return s.handleToolsList(req), true
	case "tools/call":
		if isNotification {
			return response{}, false
		}
		return s.handleToolsCall(req), true
	default:
		if isNotification {
			return response{}, false
		}
		return errorResponse(req.ID, errMethodNotFound, "unknown method: "+req.Method), true
	}
}

// handleInitialize answers the MCP handshake with the protocol version, the
// server's identity, and the one capability it offers: tools.
func (s *Server) handleInitialize(req request) response {
	result := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities": map[string]any{
			"tools": map[string]any{},
		},
		"serverInfo": map[string]any{
			"name":    serverName,
			"version": serverVersion,
		},
	}
	return okResponse(req.ID, result)
}

// handleToolsList advertises the registered tools with their JSON input schemas.
// The set is always exactly the canonical five on a servable server, because New
// refuses to return a servable Server when the set has drifted (Req 3.4).
func (s *Server) handleToolsList(req request) response {
	s.mu.Lock()
	tools := s.tools.Tools()
	s.mu.Unlock()

	list := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		list = append(list, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.InputSchema,
		})
	}
	return okResponse(req.ID, map[string]any{"tools": list})
}

// toolCallParams is the params shape of a tools/call request.
type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// handleToolsCall translates a tool call into the corresponding arena.Move and
// resolves it against the Arena. The Arena is the sole authority on the outcome
// (Req 3.1); the result returned to the client is the measured outcome plus the
// actor's fresh fog-filtered view. Malformed params produce a JSON-RPC
// invalid-params error, never a panic. An unknown tool name is method-not-found.
func (s *Server) handleToolsCall(req request) response {
	var p toolCallParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errorResponse(req.ID, errInvalidParams, "invalid tools/call params: "+err.Error())
	}
	if p.Name == "" {
		return errorResponse(req.ID, errInvalidParams, "tools/call: missing tool name")
	}

	mv, err := s.moveForTool(p.Name, p.Arguments)
	if err != nil {
		var unknown *unknownToolError
		if errors.As(err, &unknown) {
			return errorResponse(req.ID, errMethodNotFound, err.Error())
		}
		return errorResponse(req.ID, errInvalidParams, err.Error())
	}

	s.mu.Lock()
	out, applyErr := s.world.Apply(mv)
	view := s.world.ViewFor(s.teamOfActor())
	s.mu.Unlock()

	return okResponse(req.ID, s.toolResult(p.Name, mv, out, applyErr, view))
}

// teamOfActor returns the team of the bound actor, defaulting to neutral when
// the actor is not present in the world (so a view is still produced). The
// caller holds s.mu. It reads the deterministic Snapshot's ordered actor slice,
// never the world's backing maps.
func (s *Server) teamOfActor() arena.Team {
	for _, as := range s.world.Snapshot().Actors {
		if as.ID == s.actor {
			return as.Team
		}
	}
	return arena.TeamNeutral
}

// trimSpace trims ASCII whitespace from both ends of b without allocating.
func trimSpace(b []byte) []byte {
	start := 0
	for start < len(b) && asciiSpace(b[start]) {
		start++
	}
	end := len(b)
	for end > start && asciiSpace(b[end-1]) {
		end--
	}
	return b[start:end]
}

func asciiSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

// okResponse builds a success response carrying result.
func okResponse(id json.RawMessage, result any) response {
	return response{JSONRPC: "2.0", ID: id, Result: result}
}

// errorResponse builds an error response with the given code and message.
func errorResponse(id json.RawMessage, code int, msg string) response {
	return response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}
}
