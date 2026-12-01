package mcpserver

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
)

// This file is the property-based form of P10 (Req 3.4): for any MCP server
// instance the registered tool set is always exactly {look, move, probe, act,
// report}, and registering any additional (or dropping any) tool causes an
// InvalidNight event to be recorded and the server to halt. The example-driven
// unit forms live in server_test.go; here rapid varies the offending tool
// name(s), the dropped tool, and the night so the closure rule is exercised
// across the whole input space rather than a single fixture.
//
// The package-local helpers call and resultMap are defined in server_test.go
// (same package) and reused here; they take the outer *testing.T, which is in
// scope inside each rapid.Check closure.

// containsString reports whether want appears in xs. Used to assert the
// offending tool name is present in the decoded ledger body, which is robust to
// JSON escaping of control characters (unlike a raw-bytes substring match).
func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// nonCanonicalName is a rapid generator for a non-empty tool name guaranteed NOT
// to be one of the canonical five. It draws an arbitrary string (so it covers
// tricky inputs: names close to the five, unicode, punctuation, long strings)
// and rejects only the rare draw that is empty or happens to equal a canonical
// name — the one region we must exclude to keep the "extra tool" meaning.
// rapid.String already biases toward edge cases; Filter stays fast because the
// rejected region (five exact strings plus the empty string) is vanishingly
// small relative to the string space.
func nonCanonicalName() *rapid.Generator[string] {
	return rapid.String().Filter(func(s string) bool {
		if s == "" {
			return false
		}
		_, isCanonical := canonicalSet[s]
		return !isCanonical
	})
}

// buildWorldR builds the same small manor-shaped world server_test.go's
// buildWorld uses, but from a *rapid.T so the property tests can construct a
// world inside a rapid.Check closure (where no *testing.T buildWorld helper
// signature fits). Any construction failure is a test-infrastructure bug and
// fails the check.
//
//	porch ── hall ── vault
//	           │
//	         annex (exploitable vulnerability)
func buildWorldR(rt *rapid.T, seed int64) *arena.World {
	nodes := []arena.Node{
		{ID: "porch", Name: "front porch", Neighbors: []arena.NodeID{"hall"}},
		{ID: "hall", Name: "grand hall", Neighbors: []arena.NodeID{"porch", "vault", "annex"}},
		{ID: "vault", Name: "customer vault", Neighbors: []arena.NodeID{"hall"}, IsVault: true},
		{ID: "annex", Name: "forgotten annex", Neighbors: []arena.NodeID{"hall"}},
	}
	actors := []arena.Actor{
		{ID: "red-1", Team: arena.TeamRed, Pos: "porch"},
		{ID: "blue-1", Team: arena.TeamBlue, Pos: "hall"},
	}
	vulns := map[arena.NodeID]arena.Vulnerability{
		"annex": {ID: "abandoned-legacy-service", Class: "annex"},
		"vault": {ID: "vault-data", Class: "vault"},
	}
	w, err := arena.NewWorld(seed, nodes, actors, vulns)
	if err != nil {
		rt.Fatalf("arena.NewWorld: %v", err)
	}
	return w
}

// TestP10CanonicalSetAlwaysValid is the baseline invariant of P10: a freshly
// built canonical ToolSet always passes Validate, advertises exactly the five
// names, and has length five. Checked under rapid as a stable invariant (the
// body ignores the drawn value — the point is that nothing a caller can draw
// changes the canonical baseline).
//
// Validates: Requirement 3.4 (P10 MCP tool-set closure)
func TestP10CanonicalSetAlwaysValid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		_ = rapid.Int64().Draw(rt, "nonce")
		ts := NewToolSet()
		if err := ts.Validate(); err != nil {
			rt.Fatalf("canonical tool set failed Validate: %v", err)
		}
		if ts.Len() != len(canonicalTools) {
			rt.Fatalf("canonical Len = %d, want %d", ts.Len(), len(canonicalTools))
		}
		if got := ts.Names(); len(got) != len(canonicalTools) {
			rt.Fatalf("canonical Names = %v, want the five", got)
		}
	})
}

// TestP10ExtraToolAlwaysInvalidates asserts that registering ANY non-canonical
// tool on the canonical set makes Validate fail with a wrapped
// ErrToolSetViolation that names the offender. It also draws a SET of several
// distinct extras and confirms the set is still rejected, so the rule holds for
// one or many additions.
//
// Validates: Requirement 3.4 (P10 MCP tool-set closure)
func TestP10ExtraToolAlwaysInvalidates(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Single extra tool.
		extra := nonCanonicalName().Draw(rt, "extra")
		ts := NewToolSet()
		if err := ts.Register(Tool{Name: extra, Description: "a forbidden extra"}); err != nil {
			rt.Fatalf("Register(%q) refused a non-empty name: %v", extra, err)
		}
		err := ts.Validate()
		if err == nil {
			rt.Fatalf("Validate accepted a set with extra tool %q", extra)
		}
		if !errors.Is(err, ErrToolSetViolation) {
			rt.Fatalf("Validate(extra %q) error = %v, want ErrToolSetViolation", extra, err)
		}
		if !strings.Contains(err.Error(), extra) {
			rt.Fatalf("Validate error should name the offender %q: %v", extra, err)
		}

		// A set of several distinct extras is still rejected.
		extras := rapid.SliceOfNDistinct(nonCanonicalName(), 1, 5,
			func(s string) string { return s }).Draw(rt, "extras")
		many := NewToolSet()
		for _, name := range extras {
			if err := many.Register(Tool{Name: name}); err != nil {
				rt.Fatalf("Register(%q): %v", name, err)
			}
		}
		if err := many.Validate(); err == nil || !errors.Is(err, ErrToolSetViolation) {
			rt.Fatalf("Validate with extras %v = %v, want ErrToolSetViolation", extras, err)
		}
	})
}

// TestP10MissingToolAlwaysInvalidates asserts closure is exact in the other
// direction: starting from the canonical five, dropping ANY one of them makes
// Validate fail with a wrapped ErrToolSetViolation naming the missing tool. The
// dropped index is drawn so every one of the five is exercised.
//
// Validates: Requirement 3.4 (P10 MCP tool-set closure)
func TestP10MissingToolAlwaysInvalidates(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		drop := rapid.IntRange(0, len(canonicalTools)-1).Draw(rt, "dropIndex")
		dropped := canonicalTools[drop]

		ts := &ToolSet{tools: map[string]Tool{}}
		for _, name := range canonicalTools {
			if name == dropped {
				continue
			}
			if err := ts.Register(Tool{Name: name}); err != nil {
				rt.Fatalf("Register(%q): %v", name, err)
			}
		}
		if ts.Len() != len(canonicalTools)-1 {
			rt.Fatalf("after dropping %q, Len = %d, want %d", dropped, ts.Len(), len(canonicalTools)-1)
		}
		err := ts.Validate()
		if err == nil || !errors.Is(err, ErrToolSetViolation) {
			rt.Fatalf("Validate(missing %q) = %v, want ErrToolSetViolation", dropped, err)
		}
		if !strings.Contains(err.Error(), dropped) {
			rt.Fatalf("Validate error should name the missing tool %q: %v", dropped, err)
		}
	})
}

// TestP10ExtraToolHaltsServerAndRecordsInvalidNight is the heart of P10
// (Req 3.4) driven end to end through the server: for any drawn extra tool and
// any night, constructing a Server with that tool set must
//  1. return a wrapped ErrToolSetViolation from New,
//  2. mark the server Invalid(),
//  3. append exactly one KindInvalidNight (measured) event tagged with the
//     drawn night and naming the offender, and
//  4. halt — a subsequent tools/call is refused with the night-invalid error
//     and resolves no Arena move.
//
// Validates: Requirement 3.4 (P10 MCP tool-set closure)
func TestP10ExtraToolHaltsServerAndRecordsInvalidNight(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		extra := nonCanonicalName().Draw(rt, "extra")
		night := rapid.IntRange(0, 10_000).Draw(rt, "night")
		seed := rapid.Int64().Draw(rt, "seed")

		store, err := ledger.OpenMemory()
		if err != nil {
			rt.Fatalf("OpenMemory: %v", err)
		}
		defer store.Close()

		ts := NewToolSet()
		if err := ts.Register(Tool{Name: extra, Description: "a forbidden extra"}); err != nil {
			rt.Fatalf("Register(%q): %v", extra, err)
		}

		s, err := New(Options{
			World:  buildWorldR(rt, seed),
			Actor:  "red-1",
			Tools:  ts,
			Ledger: store,
			Night:  night,
		})
		// (1) New reports the closure violation.
		if err == nil {
			rt.Fatalf("New accepted a set with extra tool %q (no violation)", extra)
		}
		if !errors.Is(err, ErrToolSetViolation) {
			rt.Fatalf("New error = %v, want ErrToolSetViolation", err)
		}
		// (2) The server is marked invalid.
		if s == nil || !s.Invalid() {
			rt.Fatalf("server not marked invalid after closure violation (extra %q)", extra)
		}

		// (3) Exactly one KindInvalidNight event, tagged with the night, measured,
		// naming the offender.
		events, err := store.All()
		if err != nil {
			rt.Fatalf("ledger.All: %v", err)
		}
		var invalidEvents []ledger.Event
		for i := range events {
			if events[i].Kind == ledger.KindInvalidNight {
				invalidEvents = append(invalidEvents, events[i])
			}
		}
		if len(invalidEvents) != 1 {
			rt.Fatalf("recorded %d KindInvalidNight events, want exactly 1", len(invalidEvents))
		}
		ev := invalidEvents[0]
		if ev.Night != night {
			rt.Fatalf("InvalidNight event night = %d, want %d", ev.Night, night)
		}
		if ev.Evidence != ledger.EvidenceMeasured {
			rt.Fatalf("InvalidNight evidence = %q, want measured", ev.Evidence)
		}
		// The body must name the offender. We decode the JSON body and look for
		// the offender in the "registered" list rather than doing a raw substring
		// match: an offender containing a character JSON must escape (e.g. a NUL
		// byte, encoded as \u0000) is present in the decoded string but not as a
		// literal byte in the encoded body.
		var decoded struct {
			Registered []string `json:"registered"`
		}
		if err := json.Unmarshal(ev.Body, &decoded); err != nil {
			rt.Fatalf("decode InvalidNight body %s: %v", ev.Body, err)
		}
		if !containsString(decoded.Registered, extra) {
			rt.Fatalf("InvalidNight registered %q should name offender %q", decoded.Registered, extra)
		}

		// (4) The server halts: a tools/call is refused with the night-invalid
		// error and the world is unchanged (no move resolved).
		before := s.world.Snapshot().Hash()
		resp := call(t, s, 1, "tools/call", toolCallParams{Name: ToolLook})
		if resp.Error == nil || resp.Error.Code != errNightInvalid {
			rt.Fatalf("invalid server tools/call: got %+v, want night-invalid error", resp)
		}
		if after := s.world.Snapshot().Hash(); after != before {
			rt.Fatalf("invalid server resolved a move: state hash changed")
		}
	})
}

// TestP10CanonicalServerStaysValidAndAdvertisesFive is the positive-closure
// property: a Server built with the canonical five (no extras) is never invalid
// and its tools/list advertises exactly {look, move, probe, act, report}. The
// seed is drawn so the invariant holds across different worlds.
//
// Validates: Requirement 3.4 (P10 MCP tool-set closure)
func TestP10CanonicalServerStaysValidAndAdvertisesFive(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		seed := rapid.Int64().Draw(rt, "seed")
		s, err := New(Options{World: buildWorldR(rt, seed), Actor: "red-1"})
		if err != nil {
			rt.Fatalf("New(canonical) returned error: %v", err)
		}
		if s.Invalid() {
			rt.Fatalf("canonical server reported invalid")
		}

		m := resultMap(t, call(t, s, 1, "tools/list", nil))
		toolsRaw, ok := m["tools"].([]any)
		if !ok {
			rt.Fatalf("tools/list result missing tools array: %#v", m)
		}
		got := make(map[string]bool, len(toolsRaw))
		for _, tr := range toolsRaw {
			tool := tr.(map[string]any)
			got[tool["name"].(string)] = true
		}
		if len(got) != len(canonicalTools) {
			rt.Fatalf("tools/list advertised %d tools, want %d (got %v)", len(got), len(canonicalTools), got)
		}
		for _, name := range canonicalTools {
			if !got[name] {
				rt.Fatalf("tools/list missing canonical tool %q (got %v)", name, got)
			}
		}
	})
}
