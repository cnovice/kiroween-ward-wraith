// Package mcpserver exposes the deterministic Arena as a Model Context Protocol
// (MCP) server. It is the single front door through which an external agent (or
// Kiro itself, during development) acts on a night: the five Arena actions are
// published as the five MCP tools look, move, probe, act and report, and every
// tool call is translated into an arena.Move and resolved against the Arena with
// the same discipline the Game Master uses — the Arena is the sole authority on
// the outcome, an agent's own claim of success is never trusted (Req 3.1).
//
// # Transport
//
// MCP is JSON-RPC 2.0. Rather than pull in a heavy SDK (which would work against
// the single-static-binary and fully-offline goals of the project), this package
// hand-rolls a small JSON-RPC 2.0 server over newline-delimited stdio — the
// standard MCP transport. It understands exactly the three methods an MCP client
// needs to drive the Arena: initialize, tools/list and tools/call. Malformed
// input produces a JSON-RPC error response, never a panic.
//
// # Tool-set closure (Req 3.4, property P10)
//
// The requirement is strict: the Arena may expose agents exactly the five tools
// look, move, probe, act and report — no more, no fewer — and if any additional
// tool is ever registered the night outcome must be treated as invalid. This
// package enforces that with a ToolSet whose Validate reports any drift from the
// closed five, and a Guard that, on a violation, appends a KindInvalidNight
// event to the ledger (when one is wired) and refuses to serve. The check runs
// at construction (static validation) and again on any dynamic registration, so
// a sixth tool can never reach a client.
//
// # Safety and determinism
//
// A JSON-RPC server reading stdin is a dev/control channel; it opens no
// simulated-vulnerability ports (Req 10.2). Nothing here feeds the wall clock or
// map-iteration order into move resolution: the Arena stays the deterministic
// source of truth, so the same sequence of tool calls against the same seed
// yields the same final state.
//
// # Dependency direction
//
// mcpserver is a front door above the engine: it may import arena, ledger,
// manor, gm and sar. It must never be imported by an engine package.
package mcpserver

import (
	"fmt"
	"sort"
)

// The five tool names. This is the closed set the Arena exposes to agents; it is
// the whole of Req 3.4's allowlist and must never grow or shrink.
const (
	ToolLook   = "look"
	ToolMove   = "move"
	ToolProbe  = "probe"
	ToolAct    = "act"
	ToolReport = "report"
)

// canonicalTools is the exact, ordered set of tools the Arena is permitted to
// expose. It is the ground truth ToolSet.Validate compares against. The order is
// the stable order tools/list advertises.
var canonicalTools = []string{ToolLook, ToolMove, ToolProbe, ToolAct, ToolReport}

// canonicalSet is canonicalTools as a membership set, built once.
var canonicalSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(canonicalTools))
	for _, t := range canonicalTools {
		m[t] = struct{}{}
	}
	return m
}()

// Tool is a single MCP tool: its name, a one-line description, and the JSON
// Schema for its input. The schema is advertised verbatim in tools/list so an
// MCP client knows how to shape a tools/call.
type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any
}

// ErrToolSetViolation is returned (wrapped) by ToolSet.Validate when the
// registered tool set is not exactly the canonical five. It is the trigger for
// marking the night invalid under Req 3.4.
var ErrToolSetViolation = fmt.Errorf("mcpserver: tool-set closure violated")

// ToolSet is the set of tools a server has registered. Its defining property is
// closure: a valid ToolSet contains exactly look, move, probe, act and report.
// Register admits a tool; Validate reports whether the set still matches the
// canonical five. Keeping registration and validation on a small value makes the
// closure rule unit-testable in isolation from the JSON-RPC machinery.
type ToolSet struct {
	tools map[string]Tool
}

// NewToolSet builds the canonical ToolSet: exactly the five Arena tools, each
// with its advertised input schema. A freshly built ToolSet always passes
// Validate.
func NewToolSet() *ToolSet {
	ts := &ToolSet{tools: make(map[string]Tool, len(canonicalTools))}
	for _, t := range canonicalToolDefs() {
		ts.tools[t.Name] = t
	}
	return ts
}

// Register adds (or replaces) a tool in the set. It never panics and never
// rejects on its own — the closure rule is enforced by Validate, so a test can
// register a sixth tool and then observe the violation. An empty name is the one
// thing Register refuses, since a nameless tool cannot be addressed.
func (ts *ToolSet) Register(t Tool) error {
	if t.Name == "" {
		return fmt.Errorf("mcpserver: cannot register a tool with an empty name")
	}
	ts.tools[t.Name] = t
	return nil
}

// Names returns the registered tool names in sorted order. Sorting keeps any
// downstream iteration deterministic regardless of map order.
func (ts *ToolSet) Names() []string {
	out := make([]string, 0, len(ts.tools))
	for name := range ts.tools {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Len reports how many tools are registered.
func (ts *ToolSet) Len() int { return len(ts.tools) }

// Tools returns the registered tools in canonical order (the five, in their
// advertised order) followed by any extras in sorted order. This is the exact
// list tools/list publishes.
func (ts *ToolSet) Tools() []Tool {
	out := make([]Tool, 0, len(ts.tools))
	seen := make(map[string]struct{}, len(ts.tools))
	for _, name := range canonicalTools {
		if t, ok := ts.tools[name]; ok {
			out = append(out, t)
			seen[name] = struct{}{}
		}
	}
	// Any non-canonical tools (a closure violation) are appended in sorted order
	// so the advertised list is still deterministic while Validate flags them.
	extras := make([]string, 0)
	for name := range ts.tools {
		if _, ok := seen[name]; !ok {
			extras = append(extras, name)
		}
	}
	sort.Strings(extras)
	for _, name := range extras {
		out = append(out, ts.tools[name])
	}
	return out
}

// Validate reports whether the registered tool set is exactly the canonical
// five. It returns a wrapped ErrToolSetViolation naming the first offending tool
// (an unexpected extra, or a missing canonical one) when the set has drifted.
// This is the testable heart of property P10: register a sixth tool and Validate
// fails.
func (ts *ToolSet) Validate() error {
	// Any registered tool outside the canonical set is a violation.
	extra := make([]string, 0)
	for name := range ts.tools {
		if _, ok := canonicalSet[name]; !ok {
			extra = append(extra, name)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		return fmt.Errorf("%w: unexpected tool(s) %v registered (only %v are allowed)",
			ErrToolSetViolation, extra, canonicalTools)
	}
	// Every canonical tool must be present.
	missing := make([]string, 0)
	for _, name := range canonicalTools {
		if _, ok := ts.tools[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: missing required tool(s) %v", ErrToolSetViolation, missing)
	}
	return nil
}

// canonicalToolDefs returns the five Arena tools with their advertised JSON
// Schemas. The schemas mirror the arena.Move fields each tool maps onto:
//
//	look   {}                 → MoveLook
//	move   {to}               → MoveMove (Target = to)
//	probe  {target}           → MoveProbe (Target = target)
//	act    {kind, target}     → MoveAct (Kind = kind, Target = target)
//	report {text}             → MoveReport (Text = text)
func canonicalToolDefs() []Tool {
	str := func(desc string) map[string]any {
		return map[string]any{"type": "string", "description": desc}
	}
	obj := func(props map[string]any, required ...string) map[string]any {
		if props == nil {
			props = map[string]any{}
		}
		schema := map[string]any{
			"type":       "object",
			"properties": props,
		}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	return []Tool{
		{
			Name:        ToolLook,
			Description: "Observe the actor's current surroundings. Returns the fog-filtered view; changes no world state.",
			InputSchema: obj(nil),
		},
		{
			Name:        ToolMove,
			Description: "Relocate the acting agent to an adjacent node (or stay put).",
			InputSchema: obj(map[string]any{"to": str("destination node id (must be the current node or an immediate neighbor)")}, "to"),
		},
		{
			Name:        ToolProbe,
			Description: "Inspect a reachable node for vulnerabilities and traps.",
			InputSchema: obj(map[string]any{"target": str("node id to probe; defaults to the actor's current node when omitted")}),
		},
		{
			Name:        ToolAct,
			Description: "Perform a themed action (breach, exfiltrate, trap) against a target node, resolved against world state.",
			InputSchema: obj(map[string]any{
				"kind":   str("act kind: breach, exfiltrate, or trap"),
				"target": str("node id to act on; defaults to the actor's current node when omitted"),
			}, "kind"),
		},
		{
			Name:        ToolReport,
			Description: "Emit narration or intel. Never changes world state.",
			InputSchema: obj(map[string]any{"text": str("free-form report text")}, "text"),
		},
	}
}
