package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/manor"
)

// newTestServer builds a Server the default way (static sample provider) and
// fails the test immediately if construction errors — a failed New means the
// embedded templates or static assets did not resolve, which is the exact
// breakage this task fixes.
func newTestServer(t *testing.T) *Server {
	t.Helper()
	s, err := New()
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	if s == nil {
		t.Fatal("New() returned nil server")
	}
	return s
}

// get issues a GET against the server's Handler via httptest and returns the
// recorded response. Using the real Handler exercises the exact route table the
// binary mounts.
func get(t *testing.T, s *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// TestIndexServesManorPage checks the root path renders the manor view page:
// 200, an HTML content type, and the page shell markers the canvas script and
// template rely on (the product title, a known room name, and the canvas
// element the painter targets).
func TestIndexServesManorPage(t *testing.T) {
	s := newTestServer(t)
	rec := get(t, s, "/")

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("GET / Content-Type = %q, want text/html…", ct)
	}

	body := rec.Body.String()
	wantSubstrings := []string{
		"Ward",              // product title (template splits with the amp span)
		"WRAITH",            // second half of the title
		"Vault",             // a known manor room name (cellar.vault -> "The Vault")
		`id="manor-canvas"`, // the canvas the painter draws into
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body missing %q", want)
		}
	}
}

// TestStateEndpointReturnsRenderState checks /state serves the RenderState as
// JSON and that the sample state exhibits every Requirement 8.1 visual state the
// canvas must be able to paint: at least one vault node, one breached node, one
// fogged node, and one visible Red actor.
func TestStateEndpointReturnsRenderState(t *testing.T) {
	s := newTestServer(t)
	rec := get(t, s, "/state")

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /state status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("GET /state Content-Type = %q, want application/json…", ct)
	}

	var st RenderState
	if err := json.NewDecoder(rec.Body).Decode(&st); err != nil {
		t.Fatalf("decode /state body: %v", err)
	}
	if len(st.Nodes) == 0 {
		t.Fatal("GET /state RenderState has no nodes")
	}

	assertManorStates(t, st)
}

// TestStaticAssetsEmbedded proves the embedded static filesystem resolves: both
// the CSS and JS the template links must serve with a 200. This is the check
// that would have caught the missing static/ directory that left the package
// un-buildable.
func TestStaticAssetsEmbedded(t *testing.T) {
	s := newTestServer(t)

	for _, path := range []string{"/static/manor.css", "/static/manor.js"} {
		rec := get(t, s, path)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want %d", path, rec.Code, http.StatusOK)
		}
		if _, err := io.Copy(io.Discard, rec.Body); err != nil {
			t.Errorf("GET %s read body: %v", path, err)
		}
	}
}

// TestUnknownPathIs404 checks a stray path does not fall through to the home
// page: handleIndex only serves "/", everything else is a 404.
func TestUnknownPathIs404(t *testing.T) {
	s := newTestServer(t)
	rec := get(t, s, "/nope")
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /nope status = %d, want %d", rec.Code, http.StatusNotFound)
	}
}

// TestRenderFromSnapshotExhibitsAllStates asserts directly on the projection
// (not pixels): RenderFromSnapshot(SampleState(), SampleMeta()) yields a
// RenderState carrying all four Requirement 8.1 states — a revealed room (Blue's
// flashlight), a fogged room, a breached room, and a visible Red actor — plus
// the header meta carried through from SampleMeta.
func TestRenderFromSnapshotExhibitsAllStates(t *testing.T) {
	st := RenderFromSnapshot(SampleState(), SampleMeta())

	meta := SampleMeta()
	if st.Night != meta.Night || st.Turn != meta.Turn || st.Theme != meta.Theme {
		t.Errorf("meta = {Night:%d Turn:%d Theme:%q}, want {Night:%d Turn:%d Theme:%q}",
			st.Night, st.Turn, st.Theme, meta.Night, meta.Turn, meta.Theme)
	}
	if st.Perspective != "neutral" {
		t.Errorf("Perspective = %q, want %q (spectator snapshot)", st.Perspective, "neutral")
	}

	assertManorStates(t, st)

	// A revealed room must exist (Blue lit at least one with its flashlight).
	var revealed bool
	for _, n := range st.Nodes {
		if n.Revealed {
			revealed = true
			break
		}
	}
	if !revealed {
		t.Error("no revealed node: Blue's flashlight state is not represented")
	}
}

// TestRenderFromViewProjectsTeamPerspective exercises the fog-filtered render
// path against a real engine view. It builds the manor world, runs the same
// scripted sample sequence, then projects a neutral spectator View through
// RenderFromView. Every node present in a filtered view is "known", so the
// projection must mark them Revealed and not Fogged, and the perspective must
// echo the view's team.
func TestRenderFromViewProjectsTeamPerspective(t *testing.T) {
	v := sampleNeutralView(t)
	st := RenderFromView(v, SampleMeta())

	if st.Perspective != string(v.Team) {
		t.Errorf("Perspective = %q, want %q", st.Perspective, string(v.Team))
	}
	if len(st.Nodes) == 0 {
		t.Fatal("RenderFromView produced no nodes")
	}
	for _, n := range st.Nodes {
		if !n.Revealed {
			t.Errorf("node %q in a filtered view should be Revealed", n.ID)
		}
		if n.Fogged {
			t.Errorf("node %q in a filtered view should not be Fogged", n.ID)
		}
	}
}

// sampleNeutralView builds a real arena.World, drives it through the same
// scripted raid the sample uses, and returns the neutral spectator View. Using
// the real engine projection keeps the RenderFromView test honest without
// duplicating the view-construction logic the arena owns.
func sampleNeutralView(t *testing.T) arena.View {
	t.Helper()
	w, err := manor.NewWorld(1337)
	if err != nil {
		t.Fatalf("manor.NewWorld: %v", err)
	}
	moves := []arena.Move{
		{Actor: manor.AgentBlueHunter, Type: arena.MoveLook},
		{Actor: manor.AgentBlueHunter, Type: arena.MoveMove, Target: manor.NodeOffice},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeLobby},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeAnnex},
		{Actor: manor.AgentRedWraith, Type: arena.MoveAct, Kind: arena.ActBreach},
	}
	for _, mv := range moves {
		_, _ = w.Apply(mv)
	}
	return w.ViewFor(arena.TeamNeutral)
}

// assertManorStates checks a RenderState carries the shared invariants the
// sample manor guarantees: at least one vault node, one breached node, one
// fogged node, and one visible Red actor. Shared by the /state and direct-render
// tests so both assert the same Requirement 8.1 coverage.
func assertManorStates(t *testing.T, st RenderState) {
	t.Helper()

	var vault, breached, fogged, redActor int
	for _, n := range st.Nodes {
		if n.IsVault {
			vault++
		}
		if n.Breached {
			breached++
		}
		if n.Fogged {
			fogged++
		}
	}
	for _, a := range st.Actors {
		if a.Team == "red" {
			redActor++
		}
	}

	if vault < 1 {
		t.Errorf("vault nodes = %d, want >= 1", vault)
	}
	if breached < 1 {
		t.Errorf("breached nodes = %d, want >= 1", breached)
	}
	if fogged < 1 {
		t.Errorf("fogged nodes = %d, want >= 1", fogged)
	}
	if redActor < 1 {
		t.Errorf("red actors = %d, want >= 1", redActor)
	}
}
