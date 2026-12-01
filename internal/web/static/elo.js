/* elo.js — Ward & Wraith "Soul Standings" Elo chart (task 13.3, Req 8.3).
 *
 * Vanilla JavaScript, no framework, no CDN. One job: draw a per-team Elo rating
 * chart (Red vs Blue) into the #elo-svg element, reusing the visual language of
 * the repo-root demo.html chart — an orange/red Red line and a blue Blue line
 * over a dark grid, a 1000–1400 y-axis with gridlines at 1000/1200/1400, N-labels
 * on the x-axis, a dashed "now" marker, and the current ratings shown prominently
 * above the graph.
 *
 * Data shape (EloChart, see internal/web/elo.go):
 *   { red:  { team, points:[{seq,version,rating}], current },
 *     blue: { team, points:[...], current },
 *     baseline, min, max }
 *
 * Two data paths, mirroring manor.js/live.js:
 *   1. On load it reads the server-embedded chart from
 *      <script id="elo-data" type="application/json"> and draws immediately — no
 *      fetch needed, so the chart paints even before the network is touched (and
 *      renders at all with JS disabled, from the server-rendered headline spans).
 *   2. window.refreshElo() re-fetches /elo and redraws. live.js calls it on each
 *      SSE state frame so the standings track the running night. The chart also
 *      fetches /elo once on load to pick up anything newer than the embedded
 *      snapshot. All optional: the load draw alone satisfies the requirement.
 */

(function () {
  'use strict';

  // --- geometry (matches demo.html's viewBox 0 0 260 95) --------------------
  var PLOT_LEFT = 50;   // x of N1 (leaves room for the y-axis labels at 24).
  var PLOT_RIGHT = 230; // x of N7.
  var PLOT_TOP = 10;    // y of the 1400 gridline.
  var PLOT_BOTTOM = 66; // y of the 1000 gridline.
  var MAX_NIGHTS = 7;   // N1..N7 columns, matching the 7-night season.

  // Theme palette (mirrors manor.css / demo.html).
  var C = {
    grid: '#1e1228',
    gridLabel: '#2d1a40',
    nLabel: '#5a4a6a',
    nowMark: '#ff6a00',
    red: '#ff3030',
    blue: '#44aaff'
  };

  var SVG_NS = 'http://www.w3.org/2000/svg';

  // --- data access ----------------------------------------------------------

  function readEmbedded() {
    var el = document.getElementById('elo-data');
    if (!el) return null;
    try {
      return JSON.parse(el.textContent || el.innerText || 'null');
    } catch (err) {
      return null;
    }
  }

  // --- scaling --------------------------------------------------------------

  // yFor maps a rating to a vertical plot coordinate, clamped to the chart
  // window so a rating outside [min,max] still lands on the chart edge rather
  // than drawing off-panel.
  function yFor(rating, min, max) {
    var t = (rating - min) / (max - min);
    if (t < 0) t = 0;
    if (t > 1) t = 1;
    // Higher rating => higher on screen => smaller y.
    return PLOT_BOTTOM - t * (PLOT_BOTTOM - PLOT_TOP);
  }

  // xForIndex maps a 0-based night index to a column x, spreading N1..N7 evenly
  // between PLOT_LEFT and PLOT_RIGHT. With a single point it sits at PLOT_LEFT.
  function xForIndex(i) {
    if (MAX_NIGHTS <= 1) return PLOT_LEFT;
    var step = (PLOT_RIGHT - PLOT_LEFT) / (MAX_NIGHTS - 1);
    var x = PLOT_LEFT + i * step;
    if (x > PLOT_RIGHT) x = PLOT_RIGHT;
    return x;
  }

  // --- svg element helpers --------------------------------------------------

  function mk(tag, attrs) {
    var el = document.createElementNS(SVG_NS, tag);
    for (var k in attrs) {
      if (Object.prototype.hasOwnProperty.call(attrs, k)) {
        el.setAttribute(k, attrs[k]);
      }
    }
    return el;
  }

  function line(x1, y1, x2, y2, stroke, extra) {
    var a = { x1: x1, y1: y1, x2: x2, y2: y2, stroke: stroke };
    if (extra) {
      for (var k in extra) {
        if (Object.prototype.hasOwnProperty.call(extra, k)) a[k] = extra[k];
      }
    }
    return mk('line', a);
  }

  function text(x, y, str, fill, anchor) {
    var t = mk('text', {
      x: x, y: y,
      'font-family': 'JetBrains Mono,monospace',
      'font-size': 7,
      fill: fill,
      'text-anchor': anchor || 'middle'
    });
    t.textContent = str;
    return t;
  }

  // --- drawing --------------------------------------------------------------

  // drawSeries plots one team's rating line plus its point markers. The most
  // recent point is drawn with a slightly larger radius so the current standing
  // reads as the headline, exactly like the demo.
  function drawSeries(svg, series, colour, min, max) {
    if (!series || !series.points || series.points.length === 0) return;

    var pts = series.points;
    var coords = [];
    for (var i = 0; i < pts.length && i < MAX_NIGHTS; i++) {
      coords.push({ x: xForIndex(i), y: yFor(pts[i].rating, min, max) });
    }

    // Solid polyline through the recorded points.
    var ptsStr = coords.map(function (c) {
      return c.x.toFixed(1) + ',' + c.y.toFixed(1);
    }).join(' ');
    svg.appendChild(mk('polyline', {
      points: ptsStr,
      fill: 'none',
      stroke: colour,
      'stroke-width': 2,
      'stroke-linejoin': 'round',
      'stroke-linecap': 'round'
    }));

    // Point markers; the last one is emphasised.
    for (var j = 0; j < coords.length; j++) {
      var last = (j === coords.length - 1);
      svg.appendChild(mk('circle', {
        cx: coords[j].x.toFixed(1),
        cy: coords[j].y.toFixed(1),
        r: last ? 3 : 2.5,
        fill: colour
      }));
    }
  }

  // render clears #elo-svg and repaints the whole chart from an EloChart: grid,
  // axis labels, N-labels, the "now" marker at the latest night, both team
  // lines, and updates the headline rating spans.
  function render(chart) {
    var svg = document.getElementById('elo-svg');
    if (!svg || !chart) return;

    var min = (typeof chart.min === 'number') ? chart.min : 1000;
    var max = (typeof chart.max === 'number') ? chart.max : 1400;
    var baseline = (typeof chart.baseline === 'number') ? chart.baseline : 1200;

    // Wipe any previous drawing (or the empty server SVG) and redraw.
    while (svg.firstChild) svg.removeChild(svg.firstChild);

    // Horizontal gridlines at max, baseline, min with right-aligned labels.
    var rows = [
      { v: max, y: PLOT_TOP },
      { v: baseline, y: (PLOT_TOP + PLOT_BOTTOM) / 2 },
      { v: min, y: PLOT_BOTTOM }
    ];
    for (var i = 0; i < rows.length; i++) {
      svg.appendChild(line(28, rows[i].y, 255, rows[i].y, C.grid, { 'stroke-width': 0.5 }));
      svg.appendChild(text(24, rows[i].y + 3, String(Math.round(rows[i].v)), C.gridLabel, 'end'));
    }

    // N-labels along the x-axis.
    for (var n = 0; n < MAX_NIGHTS; n++) {
      svg.appendChild(text(xForIndex(n), 83, 'N' + (n + 1), C.nLabel, 'middle'));
    }

    // "Now" marker: a dashed vertical line at the latest recorded night across
    // both teams, so the eye lands on the current standing.
    var played = Math.max(
      chart.red && chart.red.points ? chart.red.points.length : 0,
      chart.blue && chart.blue.points ? chart.blue.points.length : 0
    );
    if (played > 0) {
      var nowX = xForIndex(Math.min(played, MAX_NIGHTS) - 1);
      svg.appendChild(line(nowX, PLOT_TOP, nowX, PLOT_BOTTOM + 10, C.nowMark, {
        'stroke-width': 0.8, 'stroke-dasharray': '3,2', opacity: 0.5
      }));
    }

    // Both team lines. Blue first so Red (usually ahead) draws on top.
    drawSeries(svg, chart.blue, C.blue, min, max);
    drawSeries(svg, chart.red, C.red, min, max);

    // Headline current ratings above the chart.
    setText('elo-red', chart.red && chart.red.current);
    setText('elo-blue', chart.blue && chart.blue.current);
  }

  function setText(id, value) {
    if (typeof value !== 'number') return;
    var el = document.getElementById(id);
    if (el) el.textContent = String(Math.round(value));
  }

  // --- live refresh ---------------------------------------------------------

  // refreshElo re-fetches /elo and redraws. Exposed on window so live.js can
  // call it on each SSE state frame; a fetch failure leaves the current chart
  // untouched (the night keeps running, the standings simply do not jump).
  function refreshElo() {
    fetch('/elo', { headers: { Accept: 'application/json' } })
      .then(function (res) { return res.ok ? res.json() : null; })
      .then(function (chart) { if (chart) render(chart); })
      .catch(function () { /* keep the last-good chart */ });
  }

  window.refreshElo = refreshElo;
  // Also expose a direct draw entry in case a caller already has chart data.
  window.renderEloChart = render;

  // --- boot -----------------------------------------------------------------

  function boot() {
    var embedded = readEmbedded();
    if (embedded) render(embedded);
    // Pick up anything newer than the embedded snapshot.
    refreshElo();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', boot);
  } else {
    boot();
  }
})();
