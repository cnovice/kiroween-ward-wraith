package mcpserver

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestServeStdioRoundTrip drives the full newline-delimited JSON-RPC transport:
// an initialize, a tools/list and a tools/call are fed in on one reader and the
// responses are read back off the writer. It confirms the stdio framing and the
// end-to-end path work, not just the Handle dispatch.
func TestServeStdioRoundTrip(t *testing.T) {
	s := newServer(t, 1)

	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`, // notification: no response
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"look"}}`,
		"", // trailing newline / blank line is ignored
	}, "\n")

	var out bytes.Buffer
	if err := s.Serve(strings.NewReader(in), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	// Decode each response line. We expect exactly three (ids 1, 2, 3); the
	// notification produces none and the blank line is skipped.
	sc := bufio.NewScanner(&out)
	var responses []response
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r response
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("decode response %q: %v", line, err)
		}
		responses = append(responses, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(responses) != 3 {
		t.Fatalf("got %d responses, want 3: %+v", len(responses), responses)
	}
	for _, r := range responses {
		if r.Error != nil {
			t.Errorf("unexpected error response: %+v", r.Error)
		}
		if r.JSONRPC != "2.0" {
			t.Errorf("response jsonrpc = %q, want 2.0", r.JSONRPC)
		}
	}
}

// TestServeMalformedLineDoesNotHaltLoop confirms a bad line yields a parse-error
// response but the server keeps serving subsequent valid requests.
func TestServeMalformedLineDoesNotHaltLoop(t *testing.T) {
	s := newServer(t, 1)
	in := strings.Join([]string{
		`{ this is not json`,
		`{"jsonrpc":"2.0","id":7,"method":"ping"}`,
		"",
	}, "\n")

	var out bytes.Buffer
	if err := s.Serve(strings.NewReader(in), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	sc := bufio.NewScanner(&out)
	var responses []response
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r response
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("decode response %q: %v", line, err)
		}
		responses = append(responses, r)
	}
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2 (parse error + ping ok)", len(responses))
	}
	if responses[0].Error == nil || responses[0].Error.Code != errParse {
		t.Errorf("first response should be a parse error, got %+v", responses[0])
	}
	if responses[1].Error != nil {
		t.Errorf("ping after a bad line should succeed, got %+v", responses[1].Error)
	}
}
