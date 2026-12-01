package mcpserver

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/ledger"
)

// buildWorld returns a small manor-shaped world for the MCP tests:
//
//	porch ── hall ── vault
//	           │
//	         annex (exploitable vulnerability)
//
// A Red actor starts on the porch and a Blue actor in the hall, mirroring the
// arena package's own fixture so the five tools can be exercised end to end.
func buildWorld(t *testing.T, seed int64) *arena.World {
	t.Helper()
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
		t.Fatalf("arena.NewWorld: %v", err)
	}
	return w
}

// newServer builds a servable Server bound to the Red actor over a fresh world.
func newServer(t *testing.T, seed int64) *Server {
	t.Helper()
	s, err := New(Options{World: buildWorld(t, seed), Actor: "red-1"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

// call drives a single id-bearing request through Handle and returns the
// response. It fails the test if no response is written (every id-bearing
// request must produce one).
func call(t *testing.T, s *Server, id int, method string, params any) response {
	t.Helper()
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			t.Fatalf("marshal params: %v", err)
		}
		raw = b
	}
	idBytes, _ := json.Marshal(id)
	resp, write := s.Handle(request{JSONRPC: "2.0", ID: idBytes, Method: method, Params: raw})
	if !write {
		t.Fatalf("method %q produced no response for an id-bearing request", method)
	}
	return resp
}

// resultMap decodes a response's Result into a map for assertions. Because the
// handlers build results as map[string]any, a JSON round-trip gives us a stable
// shape to read.
func resultMap(t *testing.T, resp response) map[string]any {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected error response: %+v", resp.Error)
	}
	b, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	return m
}

// --- tools/list advertises exactly the five tools -------------------------

func TestToolsListAdvertisesExactlyFive(t *testing.T) {
	s := newServer(t, 1)
	m := resultMap(t, call(t, s, 1, "tools/list", nil))

	toolsRaw, ok := m["tools"].([]any)
	if !ok {
		t.Fatalf("tools/list result missing tools array: %#v", m)
	}
	got := make(map[string]bool)
	for _, tr := range toolsRaw {
		tool := tr.(map[string]any)
		name := tool["name"].(string)
		got[name] = true
		if _, has := tool["inputSchema"]; !has {
			t.Errorf("tool %q missing inputSchema", name)
		}
	}
	want := map[string]bool{
		ToolLook: true, ToolMove: true, ToolProbe: true, ToolAct: true, ToolReport: true,
	}
	if len(got) != len(want) {
		t.Fatalf("tool set size = %d, want %d (got %v)", len(got), len(want), got)
	}
	for name := range want {
		if !got[name] {
			t.Errorf("tools/list missing %q", name)
		}
	}
	for name := range got {
		if !want[name] {
			t.Errorf("tools/list advertised unexpected tool %q", name)
		}
	}
}

// --- each of the five tools maps to the right arena.Move -------------------

func TestLookReturnsViewWithoutChange(t *testing.T) {
	s := newServer(t, 1)
	m := resultMap(t, call(t, s, 1, "tools/call", toolCallParams{Name: ToolLook}))
	sc := m["structuredContent"].(map[string]any)
	if sc["accepted"] != true {
		t.Fatalf("look not accepted: %#v", sc)
	}
	if _, ok := sc["view"].(map[string]any); !ok {
		t.Fatalf("look result missing view: %#v", sc)
	}
}

func TestMoveChangesStateWhenLegal(t *testing.T) {
	s := newServer(t, 1)
	// red-1 starts on porch, adjacent to hall.
	m := resultMap(t, call(t, s, 1, "tools/call",
		toolCallParams{Name: ToolMove, Arguments: json.RawMessage(`{"to":"hall"}`)}))
	sc := m["structuredContent"].(map[string]any)
	if sc["accepted"] != true {
		t.Fatalf("legal move not accepted: %#v", sc)
	}
	// The world should now place red-1 on hall.
	pos, ok := s.world.ActorPos("red-1")
	if !ok || pos != "hall" {
		t.Fatalf("after move, red-1 at %q (ok=%v), want hall", pos, ok)
	}
}

func TestMoveRejectedWhenNotAdjacent(t *testing.T) {
	s := newServer(t, 1)
	// porch is not adjacent to vault.
	m := resultMap(t, call(t, s, 1, "tools/call",
		toolCallParams{Name: ToolMove, Arguments: json.RawMessage(`{"to":"vault"}`)}))
	sc := m["structuredContent"].(map[string]any)
	if sc["accepted"] != false {
		t.Fatalf("illegal move unexpectedly accepted: %#v", sc)
	}
	if m["isError"] != true {
		t.Errorf("illegal move result isError = %v, want true", m["isError"])
	}
	if sc["reason"] != "not-adjacent" {
		t.Errorf("reason = %q, want not-adjacent", sc["reason"])
	}
	// State unchanged: red-1 still on porch.
	if pos, _ := s.world.ActorPos("red-1"); pos != "porch" {
		t.Errorf("state changed on rejected move: red-1 at %q", pos)
	}
}

func TestProbeDefaultsToCurrentNode(t *testing.T) {
	s := newServer(t, 1)
	// No target → probe current node (porch). Accepted, no change for Red.
	m := resultMap(t, call(t, s, 1, "tools/call", toolCallParams{Name: ToolProbe}))
	sc := m["structuredContent"].(map[string]any)
	if sc["accepted"] != true {
		t.Fatalf("probe of current node not accepted: %#v", sc)
	}
}

func TestActBreachResolvesAgainstState(t *testing.T) {
	s := newServer(t, 1)
	// Walk red-1 porch → hall, then breach the adjacent annex vulnerability.
	call(t, s, 1, "tools/call", toolCallParams{Name: ToolMove, Arguments: json.RawMessage(`{"to":"hall"}`)})
	m := resultMap(t, call(t, s, 2, "tools/call",
		toolCallParams{Name: ToolAct, Arguments: json.RawMessage(`{"kind":"breach","target":"annex"}`)}))
	sc := m["structuredContent"].(map[string]any)
	if sc["accepted"] != true {
		t.Fatalf("breach of vulnerable node not accepted: %#v", sc)
	}
	// The annex should now be breached in state.
	for _, n := range s.world.Snapshot().Nodes {
		if n.ID == "annex" && !n.Breached {
			t.Errorf("annex not breached after accepted breach")
		}
	}
}

func TestReportNeverChangesState(t *testing.T) {
	s := newServer(t, 1)
	before := s.world.Snapshot().Hash()
	m := resultMap(t, call(t, s, 1, "tools/call",
		toolCallParams{Name: ToolReport, Arguments: json.RawMessage(`{"text":"all quiet"}`)}))
	sc := m["structuredContent"].(map[string]any)
	if sc["accepted"] != true {
		t.Fatalf("report not accepted: %#v", sc)
	}
	if after := s.world.Snapshot().Hash(); after != before {
		t.Errorf("report changed world state")
	}
}

func TestActRequiresKind(t *testing.T) {
	s := newServer(t, 1)
	resp := call(t, s, 1, "tools/call",
		toolCallParams{Name: ToolAct, Arguments: json.RawMessage(`{"target":"annex"}`)})
	if resp.Error == nil || resp.Error.Code != errInvalidParams {
		t.Fatalf("act without kind: got %+v, want invalid-params error", resp)
	}
}

func TestUnknownToolIsMethodNotFound(t *testing.T) {
	s := newServer(t, 1)
	resp := call(t, s, 1, "tools/call", toolCallParams{Name: "teleport"})
	if resp.Error == nil || resp.Error.Code != errMethodNotFound {
		t.Fatalf("unknown tool: got %+v, want method-not-found error", resp)
	}
}

// --- tool-set closure (Req 3.4 / property P10) ----------------------------

func TestToolSetValidatePassesForCanonicalFive(t *testing.T) {
	if err := NewToolSet().Validate(); err != nil {
		t.Fatalf("canonical tool set failed Validate: %v", err)
	}
}

func TestToolSetValidateFailsOnSixthTool(t *testing.T) {
	ts := NewToolSet()
	if err := ts.Register(Tool{Name: "exfil-all", Description: "a sixth tool"}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	err := ts.Validate()
	if err == nil {
		t.Fatalf("Validate accepted a six-tool set")
	}
	if !errors.Is(err, ErrToolSetViolation) {
		t.Fatalf("Validate error = %v, want ErrToolSetViolation", err)
	}
	if !strings.Contains(err.Error(), "exfil-all") {
		t.Errorf("Validate error should name the offending tool: %v", err)
	}
}

func TestToolSetValidateFailsWhenToolMissing(t *testing.T) {
	ts := &ToolSet{tools: map[string]Tool{}}
	for _, name := range []string{ToolLook, ToolMove, ToolProbe, ToolAct} {
		_ = ts.Register(Tool{Name: name})
	}
	// report is missing.
	if err := ts.Validate(); err == nil || !errors.Is(err, ErrToolSetViolation) {
		t.Fatalf("Validate should fail on a missing tool, got %v", err)
	}
}

// TestSixthToolInvalidatesNightAndRecordsLedger is the heart of Req 3.4:
// registering a sixth tool must (a) make New refuse to return a servable server
// and (b) append a KindInvalidNight event to the wired ledger.
func TestSixthToolInvalidatesNightAndRecordsLedger(t *testing.T) {
	store, err := ledger.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer store.Close()

	ts := NewToolSet()
	_ = ts.Register(Tool{Name: "exfil-all", Description: "a forbidden sixth tool"})

	s, err := New(Options{
		World:  buildWorld(t, 1),
		Actor:  "red-1",
		Tools:  ts,
		Ledger: store,
		Night:  3,
	})
	// New returns a (non-servable) server and the violation error.
	if err == nil {
		t.Fatalf("New accepted a six-tool set (no closure violation reported)")
	}
	if !errors.Is(err, ErrToolSetViolation) {
		t.Fatalf("New error = %v, want ErrToolSetViolation", err)
	}
	if s == nil || !s.Invalid() {
		t.Fatalf("server not marked invalid after closure violation")
	}

	// A KindInvalidNight event must have been appended.
	events, err := store.All()
	if err != nil {
		t.Fatalf("ledger.All: %v", err)
	}
	var found *ledger.Event
	for i := range events {
		if events[i].Kind == ledger.KindInvalidNight {
			found = &events[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("no KindInvalidNight event recorded; got %d events", len(events))
	}
	if found.Night != 3 {
		t.Errorf("InvalidNight event night = %d, want 3", found.Night)
	}
	if found.Evidence != ledger.EvidenceMeasured {
		t.Errorf("InvalidNight evidence = %q, want measured", found.Evidence)
	}
	if !strings.Contains(string(found.Body), "exfil-all") {
		t.Errorf("InvalidNight body should name the offending tool: %s", found.Body)
	}
}

// TestInvalidatedServerRefusesToolCalls confirms that once the night is invalid,
// subsequent tool calls are rejected with the night-invalid error and resolve no
// Arena move.
func TestInvalidatedServerRefusesToolCalls(t *testing.T) {
	ts := NewToolSet()
	_ = ts.Register(Tool{Name: "exfil-all"})
	s, _ := New(Options{World: buildWorld(t, 1), Actor: "red-1", Tools: ts})
	if !s.Invalid() {
		t.Fatalf("precondition: server should be invalid")
	}
	resp := call(t, s, 1, "tools/call", toolCallParams{Name: ToolLook})
	if resp.Error == nil || resp.Error.Code != errNightInvalid {
		t.Fatalf("invalid server tool call: got %+v, want night-invalid error", resp)
	}
}

// TestReregisterInvalidatesDynamically covers the dynamic-registration path:
// swapping in a six-tool set at runtime marks the night invalid.
func TestReregisterInvalidatesDynamically(t *testing.T) {
	s := newServer(t, 1) // starts valid with the canonical five
	if s.Invalid() {
		t.Fatalf("precondition: fresh server should be valid")
	}
	bad := NewToolSet()
	_ = bad.Register(Tool{Name: "exfil-all"})
	err := s.Reregister(bad)
	if err == nil || !errors.Is(err, ErrToolSetViolation) {
		t.Fatalf("Reregister with a sixth tool: got %v, want ErrToolSetViolation", err)
	}
	if !s.Invalid() {
		t.Fatalf("server not invalidated after dynamic registration of a sixth tool")
	}
}

// --- malformed input produces errors, not panics --------------------------

func TestMalformedJSONLineIsParseError(t *testing.T) {
	s := newServer(t, 1)
	resp, write := s.dispatchLine([]byte("{not valid json\n"))
	if !write {
		t.Fatalf("malformed line produced no response")
	}
	if resp.Error == nil || resp.Error.Code != errParse {
		t.Fatalf("malformed line: got %+v, want parse error", resp)
	}
}

func TestMalformedToolCallParamsIsInvalidParams(t *testing.T) {
	s := newServer(t, 1)
	idBytes, _ := json.Marshal(1)
	// params is a JSON array where an object is required.
	resp, _ := s.Handle(request{
		JSONRPC: "2.0", ID: idBytes, Method: "tools/call",
		Params: json.RawMessage(`[1,2,3]`),
	})
	if resp.Error == nil || resp.Error.Code != errInvalidParams {
		t.Fatalf("array params: got %+v, want invalid-params error", resp)
	}
}

func TestUnknownArgumentFieldRejected(t *testing.T) {
	s := newServer(t, 1)
	resp := call(t, s, 1, "tools/call",
		toolCallParams{Name: ToolLook, Arguments: json.RawMessage(`{"surprise":true}`)})
	if resp.Error == nil || resp.Error.Code != errInvalidParams {
		t.Fatalf("unknown arg field: got %+v, want invalid-params error", resp)
	}
}

func TestUnknownMethodIsMethodNotFound(t *testing.T) {
	s := newServer(t, 1)
	resp := call(t, s, 1, "resources/list", nil)
	if resp.Error == nil || resp.Error.Code != errMethodNotFound {
		t.Fatalf("unknown method: got %+v, want method-not-found error", resp)
	}
}

func TestNotificationProducesNoResponse(t *testing.T) {
	s := newServer(t, 1)
	// No ID → notification. Even for an otherwise-valid method, no response.
	_, write := s.Handle(request{JSONRPC: "2.0", Method: "notifications/initialized"})
	if write {
		t.Fatalf("notification unexpectedly produced a response")
	}
}

func TestInitializeHandshake(t *testing.T) {
	s := newServer(t, 1)
	m := resultMap(t, call(t, s, 1, "initialize", nil))
	if m["protocolVersion"] != protocolVersion {
		t.Errorf("protocolVersion = %v, want %q", m["protocolVersion"], protocolVersion)
	}
	info, ok := m["serverInfo"].(map[string]any)
	if !ok || info["name"] != serverName {
		t.Errorf("serverInfo = %#v, want name %q", m["serverInfo"], serverName)
	}
}

// --- determinism: same tool-call sequence, same final state ---------------

func TestDeterministicToolCallSequence(t *testing.T) {
	// A fixed script of tool calls driving red-1 to breach the annex.
	script := []toolCallParams{
		{Name: ToolLook},
		{Name: ToolMove, Arguments: json.RawMessage(`{"to":"hall"}`)},
		{Name: ToolProbe, Arguments: json.RawMessage(`{"target":"annex"}`)},
		{Name: ToolAct, Arguments: json.RawMessage(`{"kind":"breach","target":"annex"}`)},
		{Name: ToolReport, Arguments: json.RawMessage(`{"text":"annex is ours"}`)},
	}
	run := func() [32]byte {
		s := newServer(t, 42)
		for i, p := range script {
			resp := call(t, s, i+1, "tools/call", p)
			if resp.Error != nil {
				t.Fatalf("script step %d errored: %+v", i, resp.Error)
			}
		}
		return s.world.Snapshot().Hash()
	}
	first := run()
	second := run()
	if first != second {
		t.Fatalf("same seed + same tool-call sequence produced different state hashes:\n  %x\n  %x", first, second)
	}
}
