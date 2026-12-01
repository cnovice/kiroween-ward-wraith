package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"

	"ward-and-wraith/internal/arena"
)

// unknownToolError names a tools/call for a tool that is not one of the five.
// handleToolsCall reports it as JSON-RPC method-not-found.
type unknownToolError struct{ name string }

func (e *unknownToolError) Error() string {
	return fmt.Sprintf("unknown tool %q (expected one of %v)", e.name, canonicalTools)
}

// toolArgs is the union of every tool's argument shape. Each tool reads only the
// fields it needs; the rest stay zero. Decoding into one struct keeps the
// translation in a single place and rejects malformed JSON uniformly.
type toolArgs struct {
	To     string `json:"to"`
	Target string `json:"target"`
	Kind   string `json:"kind"`
	Text   string `json:"text"`
}

// moveForTool translates a tool name and its raw JSON arguments into the
// arena.Move the Arena resolves. It binds the move's Actor to the server's actor
// — a tool call never names an actor, the server does. It validates each tool's
// required arguments and returns a descriptive error (surfaced as JSON-RPC
// invalid-params) rather than letting a malformed call reach the Arena as a
// malformed move. An unknown tool name yields *unknownToolError.
//
// The five mappings (design, "mcpserver"):
//
//	look   {}              → {Type: MoveLook}
//	move   {to}            → {Type: MoveMove,   Target: to}
//	probe  {target?}       → {Type: MoveProbe,  Target: target}
//	act    {kind, target?} → {Type: MoveAct,    Kind: kind, Target: target}
//	report {text}          → {Type: MoveReport, Text: text}
func (s *Server) moveForTool(name string, rawArgs json.RawMessage) (arena.Move, error) {
	args, err := decodeArgs(rawArgs)
	if err != nil {
		return arena.Move{}, err
	}

	mv := arena.Move{Actor: s.actor}
	switch name {
	case ToolLook:
		mv.Type = arena.MoveLook
	case ToolMove:
		if args.To == "" {
			return arena.Move{}, fmt.Errorf("tool %q requires a non-empty \"to\" node id", ToolMove)
		}
		mv.Type = arena.MoveMove
		mv.Target = arena.NodeID(args.To)
	case ToolProbe:
		// target is optional: an empty target defaults to the actor's current
		// node, matching the Arena's own probe defaulting.
		mv.Type = arena.MoveProbe
		mv.Target = arena.NodeID(args.Target)
	case ToolAct:
		if args.Kind == "" {
			return arena.Move{}, fmt.Errorf("tool %q requires a non-empty \"kind\"", ToolAct)
		}
		mv.Type = arena.MoveAct
		mv.Kind = arena.ActKind(args.Kind)
		mv.Target = arena.NodeID(args.Target)
	case ToolReport:
		mv.Type = arena.MoveReport
		mv.Text = args.Text
	default:
		return arena.Move{}, &unknownToolError{name: name}
	}
	return mv, nil
}

// decodeArgs decodes tool arguments. Absent arguments (an MCP look call often
// omits them) decode to the zero toolArgs. Malformed JSON is an error, never a
// panic. Unknown fields are rejected so a caller cannot smuggle extra data past
// the tool's documented schema.
func decodeArgs(rawArgs json.RawMessage) (toolArgs, error) {
	var args toolArgs
	if len(rawArgs) == 0 {
		return args, nil
	}
	dec := json.NewDecoder(bytes.NewReader(rawArgs))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return toolArgs{}, fmt.Errorf("invalid tool arguments: %w", err)
	}
	return args, nil
}

// toolResult builds the MCP tools/call result for a resolved move. The result
// carries the measured outcome (accepted, reason, what changed, whether the
// vault fell) and the actor's fresh fog-filtered view — the authoritative state
// per Req 3.1, never the caller's claim. When the Arena rejected the move,
// isError is true and reason carries the Arena's stable rejection code; the call
// still returns a well-formed result (an illegal move is data, not a protocol
// error).
//
// The shape follows MCP's tools/call result: a content array plus a structured
// payload. We emit a single text content block (a human-readable summary) and a
// structuredContent object the agent can parse.
func (s *Server) toolResult(tool string, mv arena.Move, out arena.Outcome, applyErr error, view arena.View) map[string]any {
	reason := out.Reason
	if applyErr != nil && reason == "" {
		reason = "rejected"
	}

	structured := map[string]any{
		"tool":          tool,
		"actor":         string(mv.Actor),
		"accepted":      out.Accepted,
		"reason":        reason,
		"changed":       out.Changed,
		"vaultBreached": out.VaultBreached,
		"view":          viewToMap(view),
	}

	var summary string
	if out.Accepted {
		if len(out.Changed) > 0 {
			summary = fmt.Sprintf("%s accepted: %v", tool, out.Changed)
		} else {
			summary = fmt.Sprintf("%s accepted (%s)", tool, reason)
		}
	} else {
		summary = fmt.Sprintf("%s rejected: %s", tool, reason)
	}

	return map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": summary},
		},
		"isError":           !out.Accepted,
		"structuredContent": structured,
	}
}

// viewToMap projects a fog-filtered View into a plain map for the JSON result.
// It walks the View's already-ordered Nodes and Actors slices, so the output is
// deterministic and independent of map-iteration order.
func viewToMap(v arena.View) map[string]any {
	nodes := make([]map[string]any, 0, len(v.Nodes))
	for _, n := range v.Nodes {
		neighbors := make([]string, 0, len(n.Neighbors))
		for _, nb := range n.Neighbors {
			neighbors = append(neighbors, string(nb))
		}
		nodes = append(nodes, map[string]any{
			"id":        string(n.ID),
			"name":      n.Name,
			"neighbors": neighbors,
			"isVault":   n.IsVault,
			"breached":  n.Breached,
			"trapped":   n.Trapped,
			"hasVuln":   n.HasVuln,
		})
	}
	actors := make([]map[string]any, 0, len(v.Actors))
	for _, a := range v.Actors {
		actors = append(actors, map[string]any{
			"id":   string(a.ID),
			"team": string(a.Team),
			"pos":  string(a.Pos),
		})
	}
	return map[string]any{
		"team":   string(v.Team),
		"nodes":  nodes,
		"actors": actors,
	}
}
