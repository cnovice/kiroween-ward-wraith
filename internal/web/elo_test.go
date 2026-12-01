package web

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/evolve"
)

// recordSampleMatches opens an in-memory EloStore and records a few matches
// between a Red and a Blue team version so their ratings diverge from the
// 1200 baseline. Red wins the first two and draws the third, so Red climbs and
// Blue falls — enough spread to exercise the projection and give both teams a
// non-trivial series. It returns the store and the two team versions.
func recordSampleMatches(t *testing.T) (*evolve.EloStore, evolve.TeamVersion, evolve.TeamVersion) {
	t.Helper()
	store, err := evolve.OpenEloMemory()
	if err != nil {
		t.Fatalf("OpenEloMemory() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	red := evolve.TeamVersion{Team: arena.TeamRed, Version: 1}
	blue := evolve.TeamVersion{Team: arena.TeamBlue, Version: 1}

	for _, scoreA := range []float64{evolve.ScoreWin, evolve.ScoreWin, evolve.ScoreDraw} {
		if _, err := store.RecordMatch(red, blue, scoreA); err != nil {
			t.Fatalf("RecordMatch(red, blue, %v) error = %v", scoreA, err)
		}
	}
	return store, red, blue
}

// TestEloChartFromStore checks the projection reads both teams' history, orders
// each series by match sequence, and reports each team's headline Current equal
// to the store's Rating for that version.
func TestEloChartFromStore(t *testing.T) {
	store, red, blue := recordSampleMatches(t)

	chart, err := EloChartFromStore(store)
	if err != nil {
		t.Fatalf("EloChartFromStore() error = %v", err)
	}

	if chart.Red.Team != string(arena.TeamRed) {
		t.Errorf("Red.Team = %q, want %q", chart.Red.Team, arena.TeamRed)
	}
	if chart.Blue.Team != string(arena.TeamBlue) {
		t.Errorf("Blue.Team = %q, want %q", chart.Blue.Team, arena.TeamBlue)
	}

	// Three matches -> three points per team.
	if len(chart.Red.Points) != 3 {
		t.Fatalf("Red.Points len = %d, want 3", len(chart.Red.Points))
	}
	if len(chart.Blue.Points) != 3 {
		t.Fatalf("Blue.Points len = %d, want 3", len(chart.Blue.Points))
	}

	// Points must be ordered by ascending match sequence.
	assertSeqOrder(t, "red", chart.Red.Points)
	assertSeqOrder(t, "blue", chart.Blue.Points)

	// Headline Current must equal the store's current rating for each version.
	wantRed, err := store.Rating(red)
	if err != nil {
		t.Fatalf("Rating(red) error = %v", err)
	}
	wantBlue, err := store.Rating(blue)
	if err != nil {
		t.Fatalf("Rating(blue) error = %v", err)
	}
	if chart.Red.Current != wantRed {
		t.Errorf("Red.Current = %v, want %v", chart.Red.Current, wantRed)
	}
	if chart.Blue.Current != wantBlue {
		t.Errorf("Blue.Current = %v, want %v", chart.Blue.Current, wantBlue)
	}

	// The last point's rating must match the headline Current.
	if last := chart.Red.Points[len(chart.Red.Points)-1].Rating; last != chart.Red.Current {
		t.Errorf("Red last point rating = %v, want Current %v", last, chart.Red.Current)
	}

	// Red won, so it must have risen above Blue.
	if chart.Red.Current <= chart.Blue.Current {
		t.Errorf("Red.Current (%v) should exceed Blue.Current (%v) after Red's wins",
			chart.Red.Current, chart.Blue.Current)
	}

	// Axis bounds and baseline must be the documented window.
	if chart.Baseline != evolve.StartRating {
		t.Errorf("Baseline = %v, want %v", chart.Baseline, evolve.StartRating)
	}
	if chart.Min != defaultEloMin || chart.Max != defaultEloMax {
		t.Errorf("axis = [%v,%v], want [%v,%v]", chart.Min, chart.Max, defaultEloMin, defaultEloMax)
	}
}

// assertSeqOrder fails if the points are not in strictly ascending Seq order.
func assertSeqOrder(t *testing.T, team string, pts []EloPoint) {
	t.Helper()
	for i := 1; i < len(pts); i++ {
		if pts[i].Seq <= pts[i-1].Seq {
			t.Errorf("%s points not seq-ordered: point[%d].Seq=%d <= point[%d].Seq=%d",
				team, i, pts[i].Seq, i-1, pts[i-1].Seq)
		}
	}
}

// TestEloEndpointStoreBacked checks GET /elo on a store-backed server returns
// 200 application/json and decodes to an EloChart whose two team series are
// non-empty and carry the correct team labels.
func TestEloEndpointStoreBacked(t *testing.T) {
	store, _, _ := recordSampleMatches(t)

	s, err := New(WithEloStore(store))
	if err != nil {
		t.Fatalf("New(WithEloStore) error = %v", err)
	}

	chart := decodeEloEndpoint(t, s)

	if chart.Red.Team != string(arena.TeamRed) || chart.Blue.Team != string(arena.TeamBlue) {
		t.Errorf("teams = {%q,%q}, want {red,blue}", chart.Red.Team, chart.Blue.Team)
	}
	if len(chart.Red.Points) == 0 {
		t.Error("store-backed /elo: Red series is empty")
	}
	if len(chart.Blue.Points) == 0 {
		t.Error("store-backed /elo: Blue series is empty")
	}
}

// TestEloEndpointSampleDefault checks the default (no store) server still serves
// a non-empty two-team chart at GET /elo, so the demo/offline page renders a
// believable graph.
func TestEloEndpointSampleDefault(t *testing.T) {
	s := newTestServer(t)

	chart := decodeEloEndpoint(t, s)

	if len(chart.Red.Points) == 0 || len(chart.Blue.Points) == 0 {
		t.Fatalf("sample /elo series empty: red=%d blue=%d",
			len(chart.Red.Points), len(chart.Blue.Points))
	}
	// The sample mirrors the demo's headline figures.
	if chart.Red.Current <= chart.Blue.Current {
		t.Errorf("sample Red.Current (%v) should exceed Blue.Current (%v)",
			chart.Red.Current, chart.Blue.Current)
	}
}

// decodeEloEndpoint issues GET /elo, asserts the status and content type, and
// returns the decoded EloChart. Shared by the store-backed and sample tests.
func decodeEloEndpoint(t *testing.T, s *Server) EloChart {
	t.Helper()
	rec := get(t, s, "/elo")

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /elo status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("GET /elo Content-Type = %q, want application/json…", ct)
	}

	var chart EloChart
	if err := json.NewDecoder(rec.Body).Decode(&chart); err != nil {
		t.Fatalf("decode /elo body: %v", err)
	}
	return chart
}

// TestIndexHasEloChartMarkup checks the manor page carries the standings chart
// markup the chart JS targets: the panel container, the SVG element, and the
// headline rating spans, plus the embedded elo data and the elo.js script. This
// is the "chart container present in the page HTML" check.
func TestIndexHasEloChartMarkup(t *testing.T) {
	s := newTestServer(t)
	rec := get(t, s, "/")

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want %d", rec.Code, http.StatusOK)
	}

	body := rec.Body.String()
	wantSubstrings := []string{
		`id="elo-panel"`, // the standings panel container
		`id="elo-svg"`,   // the SVG the chart JS draws into
		`id="elo-red"`,   // Red headline rating span
		`id="elo-blue"`,  // Blue headline rating span
		`id="elo-data"`,  // embedded EloChart JSON
		`/static/elo.js`, // the chart script
		"Soul Standings", // the themed panel title
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body missing %q", want)
		}
	}
}

// TestEloStaticAssetServes checks the new elo.js asset serves with a 200 from
// the embedded static filesystem, alongside the existing assets.
func TestEloStaticAssetServes(t *testing.T) {
	s := newTestServer(t)

	rec := get(t, s, "/static/elo.js")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/elo.js status = %d, want %d", rec.Code, http.StatusOK)
	}
	if _, err := io.Copy(io.Discard, rec.Body); err != nil {
		t.Errorf("GET /static/elo.js read body: %v", err)
	}
}
