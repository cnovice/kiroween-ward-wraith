package web

// elo.go — the per-team Elo chart data source and projection (task 13.3).
//
// This file fills the last Web UI seam: GET /elo, the data the "Soul Standings"
// chart draws (Req 8.3, "display a per-night Elo chart for both teams"). It
// mirrors the shape of the rest of the web layer:
//
//   - EloChart is a flat, JSON-friendly projection of per-team rating history —
//     the web-layer analogue of RenderState, but for the standings chart. The
//     vanilla-JS chart (static/elo.js) reads it directly and draws two lines
//     (Red vs Blue) with no further round-trips.
//   - EloSource is the seam between the server and whatever produces rating
//     history, exactly as StateProvider is the seam for the manor state: a
//     static sample (sampleEloSource) for the demo/offline case, or a live
//     store-backed source wired by the serve command.
//   - EloChartFromStore projects an evolve.EloStore's History(red)/History(blue)
//     into an EloChart. It is deterministic: points are ordered by match
//     sequence (the store already returns history in ascending match-seq order),
//     never by wall clock.
//
// # Dependency direction
//
// web sits at the top of the stack and may import evolve (it already imports
// arena, manor, gm, ledger, referee and night). No engine package imports web.
// This keeps the chart's data source inside the web layer while the rating math
// and storage stay in evolve.
//
// # Reusing the demo chart's visual language
//
// The repo-root demo.html ships a polished "Soul Standings" chart: an orange/red
// Red line and a blue Blue line over a dark grid, a 1000–1400 y-axis with
// gridlines at 1000/1200/1400, N1..N7 on the x-axis, and the current ratings
// shown prominently above the chart. elo.js redraws that exact look from an
// EloChart; the sample source below produces a believable both-teams-diverging-
// from-1200 chart so GET / renders the standings even with no live store yet,
// just as sampleProvider does for the manor state.

import (
	"encoding/json"
	"net/http"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/evolve"
)

// EloPoint is one plotted sample on a team's rating line: the match sequence it
// was recorded under (the x value) and the rating the team held immediately
// after that match (the y value). Points on a series are ordered by Seq
// ascending, so the line is drawn left-to-right in match order with no wall
// clock involved.
type EloPoint struct {
	// Seq is the match sequence number this rating was recorded under. It is the
	// x coordinate; the chart maps it to an N-label position (N1, N2, …).
	Seq int64 `json:"seq"`
	// Version is the team playbook version in effect at this point, carried so a
	// tooltip can show which playbook earned the rating.
	Version int `json:"version"`
	// Rating is the team's rating immediately after match Seq — the y value.
	Rating float64 `json:"rating"`
}

// EloSeries is one team's rating line: the ordered points plus the headline
// current rating the chart shows prominently above the graph.
type EloSeries struct {
	// Team is "red" or "blue".
	Team string `json:"team"`
	// Points are the rating samples in ascending match-sequence order. Empty for
	// a team that has never played a match (the chart then shows only the
	// baseline).
	Points []EloPoint `json:"points"`
	// Current is the team's latest rating — the last point's rating, or the
	// StartRating baseline when the team has no points yet. This is the big
	// number the chart prints above the line.
	Current float64 `json:"current"`
}

// EloChart is the whole standings payload: both teams' series plus the chart's
// fixed axis bounds and the Elo baseline, so the client needs no hard-coded
// constants and the Go layer owns the chart's shape. It is the EloSource
// analogue of RenderState.
type EloChart struct {
	// Red is the Red (wraiths) rating series.
	Red EloSeries `json:"red"`
	// Blue is the Blue (hunters) rating series.
	Blue EloSeries `json:"blue"`
	// Baseline is the starting rating both teams begin from (StartRating),
	// drawn as the centre gridline.
	Baseline float64 `json:"baseline"`
	// Min and Max are the y-axis bounds the chart draws between, matching the
	// demo's 1000–1400 window so a believable spread fills the panel.
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

// defaultEloMin and defaultEloMax are the chart's y-axis window, matching the
// demo's 1000/1200/1400 gridlines. Keeping them server-side means the client
// draws whatever window the data source declares.
const (
	defaultEloMin = 1000.0
	defaultEloMax = 1400.0
)

// EloSource supplies the EloChart the server serves at GET /elo and embeds for
// the standings panel. It is the seam between the web layer and whatever
// produces rating history: a static sample for the demo/offline case, or a
// store-backed source wired by the serve command. It mirrors StateProvider.
type EloSource interface {
	// Standings returns the current per-team rating chart. It is called on every
	// page load and /elo request.
	Standings() EloChart
}

// EloFunc adapts a plain function to an EloSource, mirroring StateFunc.
type EloFunc func() EloChart

// Standings satisfies EloSource.
func (f EloFunc) Standings() EloChart { return f() }

// EloChartFromStore projects an evolve.EloStore's rating history into an
// EloChart by reading History(red) and History(blue). Each team's per-match
// RatingRecords become one EloSeries, ordered by match sequence (History
// already returns ascending match-seq order, so the series is deterministic and
// free of wall-clock influence). Each team's headline Current is its latest
// record's rating, or StartRating when the team has no history yet.
//
// A team may span multiple playbook versions over its history; all of a team's
// records are plotted on the one line (the x axis is match sequence, not
// version), with each point carrying its Version for tooltips.
func EloChartFromStore(elo *evolve.EloStore) (EloChart, error) {
	red, err := seriesFromStore(elo, arena.TeamRed)
	if err != nil {
		return EloChart{}, err
	}
	blue, err := seriesFromStore(elo, arena.TeamBlue)
	if err != nil {
		return EloChart{}, err
	}
	return EloChart{
		Red:      red,
		Blue:     blue,
		Baseline: evolve.StartRating,
		Min:      defaultEloMin,
		Max:      defaultEloMax,
	}, nil
}

// seriesFromStore reads one team's history and projects it into an EloSeries.
// The store returns records in ascending match-seq order, so the points are
// already in draw order; Current is the last record's rating or the baseline.
func seriesFromStore(elo *evolve.EloStore, team arena.Team) (EloSeries, error) {
	recs, err := elo.History(team)
	if err != nil {
		return EloSeries{}, err
	}
	s := EloSeries{Team: string(team), Current: evolve.StartRating}
	for _, r := range recs {
		s.Points = append(s.Points, EloPoint{
			Seq:     r.Seq,
			Version: r.Version,
			Rating:  r.Rating,
		})
		s.Current = r.Rating // last wins; records are seq-ordered.
	}
	return s, nil
}

// storeEloSource adapts an evolve.EloStore to the EloSource seam. Standings
// re-projects the store on every call so a chart fetched mid-run reflects the
// latest recorded matches. A projection error (store read failure) falls back
// to the sample chart so the panel still renders rather than erroring the page.
type storeEloSource struct {
	store *evolve.EloStore
}

func (s storeEloSource) Standings() EloChart {
	chart, err := EloChartFromStore(s.store)
	if err != nil {
		return sampleEloChart()
	}
	return chart
}

// sampleEloSource is the default EloSource: it returns a believable scripted
// standings chart so the page renders a full two-line graph before a live Elo
// store is wired, mirroring how sampleProvider backs the manor state. The
// numbers echo the demo's Night-3 framing (Red ahead, Blue behind, both
// diverging from the 1200 baseline).
type sampleEloSource struct{}

func (sampleEloSource) Standings() EloChart { return sampleEloChart() }

// sampleEloChart builds the demo's standings: three recorded matches so far
// (nights 1–3), Red climbing from 1200 and Blue dipping, matching demo.html's
// 1247 / 1153 headline figures. Deterministic and self-contained.
func sampleEloChart() EloChart {
	red := EloSeries{Team: string(arena.TeamRed), Current: 1247}
	blue := EloSeries{Team: string(arena.TeamBlue), Current: 1153}
	// Red and Blue start equal at the baseline and diverge each night. The
	// values mirror the demo's rising-Red / falling-Blue shape.
	redRatings := []float64{1216, 1232, 1247}
	blueRatings := []float64{1184, 1168, 1153}
	for i := range redRatings {
		seq := int64(i + 1)
		red.Points = append(red.Points, EloPoint{Seq: seq, Version: 1, Rating: redRatings[i]})
		blue.Points = append(blue.Points, EloPoint{Seq: seq, Version: 1, Rating: blueRatings[i]})
	}
	return EloChart{
		Red:      red,
		Blue:     blue,
		Baseline: evolve.StartRating,
		Min:      defaultEloMin,
		Max:      defaultEloMax,
	}
}

// handleElo returns the current EloChart as JSON (the data the standings chart
// fetches and draws). It follows the /state handler pattern exactly: set the
// JSON content type, stream-encode the source's projection, and report a 500
// only on an encode failure.
func (s *Server) handleElo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(s.elo.Standings()); err != nil {
		http.Error(w, "web: encode elo", http.StatusInternalServerError)
	}
}
