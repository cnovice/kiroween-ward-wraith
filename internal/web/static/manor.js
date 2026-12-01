/* manor.js — Ward & Wraith manor view canvas painter (task 13.1).
 *
 * Vanilla JavaScript, no framework, no imports, plain Canvas 2D. This script is
 * a dumb painter: it reads a RenderState (the exact JSON shape the Go web layer
 * emits — see internal/web/render.go) and draws Localhost Manor's floor plan
 * with fog of war, Blue's flashlight (revealed rooms), breaches, the vault,
 * vulnerabilities and the crew markers.
 *
 * The initial RenderState is embedded in the page by the server inside
 * <script id="manor-state" type="application/json">, so there is NO fetch on
 * load. window.renderManor(state) is exposed as the seam task 13.2 will call
 * with live state pushed over SSE — this task does NOT implement SSE.
 *
 * RenderState shape (JSON tags, matching render.go):
 *   { night, turn, theme, perspective,
 *     nodes:  [{ id, name, floor, col, revealed, fogged, breached,
 *                isVault, hasVuln, vulnLabel, vulnReal, trapped }],
 *     edges:  [{ from, to }],
 *     actors: [{ id, team, pos, marker }],
 *     legend: [{ key, label }] }
 */

(function () {
  'use strict';

  // --- theme palette (mirrors manor.css / demo.html) -----------------------
  var C = {
    bg: '#06040a',
    floorBand: ['#0a0612', '#080410', '#06040e', '#050312'],
    divider: '#2d1a40',
    corridor: '#2d1a40',
    nodeDark: '#0f0820',
    nodeStroke: '#2d1a40',
    revealedFill: '#0a0818',
    revealedStroke: '#2277dd',
    fogFill: '#0a0810',
    fogStroke: '#1e1228',
    breachedFill: '#1a0505',
    breachedStroke: '#cc1a1a',
    vaultFill: '#200505',
    vaultStroke: '#ff3030',
    vulnFill: '#1a0e00',
    vulnStroke: '#ff6a00',
    red2: '#ff3030',
    blue2: '#44aaff',
    orange2: '#ff9500',
    text: '#c8bcd4',
    textDim: '#5a4a6a',
    textBright: '#ede0f8'
  };

  // Top-to-bottom floor order, matching render.go FloorOrder. Any floor not in
  // this list is appended after these in first-seen order so the canvas never
  // drops a room.
  var FLOOR_ORDER = ['cellar', 'ground', 'floor1', 'floor2'];

  // Pretty floor labels for the band captions.
  var FLOOR_LABELS = {
    cellar: 'CELLAR',
    ground: 'GROUND FLOOR',
    floor1: '1ST FLOOR',
    floor2: '2ND FLOOR'
  };

  // Layout constants, in CSS pixels. The canvas scales content to fit, so these
  // are nominal sizes for a comfortable room.
  var PAD = 44;          // outer margin around the whole plan
  var BAND_GAP = 14;     // vertical gap between floor bands
  var NODE_GAP_X = 20;   // horizontal gap between rooms on a floor
  var NODE_H = 58;       // room height
  var NODE_RADIUS = 7;   // rounded-rect corner radius

  // Module state: the last RenderState drawn and the canvas/context. Keeping
  // the last state lets a resize redraw without the caller re-supplying it.
  var canvas = null;
  var ctx = null;
  var lastState = null;

  // ------------------------------------------------------------------------
  // Layout: assign every node an (x, y, w, h) rectangle.
  //
  // Rooms are grouped into floor bands top-to-bottom (cellar first). Within a
  // band, rooms are ordered by their `col` index left-to-right and share the
  // band's full width equally. Returns { positions, bands } where positions is
  // nodeID -> rect and bands is the list of floor descriptors for painting
  // backgrounds and labels.
  // ------------------------------------------------------------------------
  function layout(state, cssW, cssH) {
    // Bucket nodes by floor.
    var byFloor = {};
    var floorSeen = [];
    for (var i = 0; i < state.nodes.length; i++) {
      var n = state.nodes[i];
      var f = n.floor || 'ground';
      if (!byFloor[f]) {
        byFloor[f] = [];
        floorSeen.push(f);
      }
      byFloor[f].push(n);
    }

    // Determine band order: known floors in FLOOR_ORDER first, then any extras
    // in first-seen order.
    var order = [];
    for (var k = 0; k < FLOOR_ORDER.length; k++) {
      if (byFloor[FLOOR_ORDER[k]]) order.push(FLOOR_ORDER[k]);
    }
    for (var s = 0; s < floorSeen.length; s++) {
      if (order.indexOf(floorSeen[s]) === -1) order.push(floorSeen[s]);
    }

    // Sort each floor's rooms by column (numeric), then by id so the layout is
    // deterministic even if two rooms share a column.
    for (var o = 0; o < order.length; o++) {
      byFloor[order[o]].sort(function (a, b) {
        if (a.col !== b.col) return a.col - b.col;
        return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
      });
    }

    var bandCount = order.length || 1;
    var usableH = cssH - PAD * 2 - BAND_GAP * (bandCount - 1);
    var bandH = Math.max(NODE_H + 24, usableH / bandCount);
    var usableW = cssW - PAD * 2;

    var positions = {};
    var bands = [];

    for (var b = 0; b < order.length; b++) {
      var floor = order[b];
      var rooms = byFloor[floor];
      var bandY = PAD + b * (bandH + BAND_GAP);

      bands.push({
        floor: floor,
        label: FLOOR_LABELS[floor] || floor.toUpperCase(),
        x: PAD,
        y: bandY,
        w: usableW,
        h: bandH,
        index: b
      });

      // Each room gets an equal slice of the band width.
      var count = rooms.length || 1;
      var slotW = (usableW - NODE_GAP_X * (count - 1)) / count;
      var nodeY = bandY + (bandH - NODE_H) / 2;

      for (var r = 0; r < rooms.length; r++) {
        var room = rooms[r];
        var nodeX = PAD + r * (slotW + NODE_GAP_X);
        positions[room.id] = {
          x: nodeX,
          y: nodeY,
          w: slotW,
          h: NODE_H,
          cx: nodeX + slotW / 2,
          cy: nodeY + NODE_H / 2,
          node: room
        };
      }
    }

    return { positions: positions, bands: bands };
  }

  // ------------------------------------------------------------------------
  // Drawing helpers.
  // ------------------------------------------------------------------------

  // roundRect traces a rounded rectangle path (older Canvas 2D lacks the native
  // helper in some engines, so we draw it by hand).
  function roundRect(c, x, y, w, h, radius) {
    var rr = Math.min(radius, w / 2, h / 2);
    c.beginPath();
    c.moveTo(x + rr, y);
    c.arcTo(x + w, y, x + w, y + h, rr);
    c.arcTo(x + w, y + h, x, y + h, rr);
    c.arcTo(x, y + h, x, y, rr);
    c.arcTo(x, y, x + w, y, rr);
    c.closePath();
  }

  // nodeStyle maps a node's render state to its fill/stroke/label colours. The
  // precedence mirrors the server-side room classing: breached > vault > vuln >
  // revealed > fogged > plain. A fogged room is drawn darkened at low opacity so
  // the audience still sees the unexplored shape of the house.
  function nodeStyle(n) {
    if (n.breached) {
      return { fill: C.breachedFill, stroke: C.breachedStroke, strokeW: 2.5,
               label: C.red2, glow: 'rgba(204,26,26,0.45)', alpha: 1 };
    }
    if (n.isVault) {
      return { fill: C.vaultFill, stroke: C.vaultStroke, strokeW: 3,
               label: C.red2, glow: 'rgba(255,48,48,0.6)', alpha: 1, pulse: true };
    }
    if (n.hasVuln) {
      return { fill: C.vulnFill, stroke: C.vulnStroke, strokeW: 2,
               label: C.orange2, glow: 'rgba(255,106,0,0.5)',
               alpha: n.fogged ? 0.6 : 1 };
    }
    if (n.revealed) {
      return { fill: C.revealedFill, stroke: C.revealedStroke, strokeW: 2.5,
               label: C.blue2, glow: 'rgba(34,119,221,0.4)', alpha: 1 };
    }
    if (n.fogged) {
      return { fill: C.fogFill, stroke: C.fogStroke, strokeW: 1,
               label: C.textDim, glow: null, alpha: 0.4 };
    }
    return { fill: C.nodeDark, stroke: C.nodeStroke, strokeW: 2,
             label: '#8b6ac9', glow: null, alpha: 1 };
  }

  // drawBands paints the floor-band backgrounds, dashed dividers and labels.
  function drawBands(c, bands) {
    for (var i = 0; i < bands.length; i++) {
      var band = bands[i];
      c.save();
      c.globalAlpha = 0.55;
      c.fillStyle = C.floorBand[band.index % C.floorBand.length];
      c.fillRect(0, band.y - BAND_GAP / 2, c.canvas._cssW, band.h + BAND_GAP);
      c.restore();

      // Dashed divider above every band except the first.
      if (i > 0) {
        c.save();
        c.strokeStyle = C.divider;
        c.lineWidth = 1.5;
        c.setLineDash([10, 6]);
        c.beginPath();
        c.moveTo(0, band.y - BAND_GAP / 2);
        c.lineTo(c.canvas._cssW, band.y - BAND_GAP / 2);
        c.stroke();
        c.restore();
      }

      // Candle-lit floor caption.
      c.save();
      c.fillStyle = '#3d2a50';
      c.font = "13px 'Creepster', cursive";
      c.textAlign = 'left';
      c.textBaseline = 'top';
      c.fillText('🕯️ ' + band.label, 12, band.y + 4);
      c.restore();
    }
  }

  // drawEdges paints corridors as lines between the centres of node rects. An
  // edge is skipped if either endpoint is missing from the layout (e.g. a
  // fog-filtered view that dropped a node).
  function drawEdges(c, state, positions) {
    c.save();
    c.strokeStyle = C.corridor;
    c.lineWidth = 2;
    for (var i = 0; i < state.edges.length; i++) {
      var e = state.edges[i];
      var a = positions[e.from];
      var b = positions[e.to];
      if (!a || !b) continue;
      c.beginPath();
      c.moveTo(a.cx, a.cy);
      c.lineTo(b.cx, b.cy);
      c.stroke();
    }
    c.restore();
  }

  // drawNodes paints each room rectangle, its themed name and any glyphs.
  function drawNodes(c, state, positions, pulse) {
    for (var i = 0; i < state.nodes.length; i++) {
      var n = state.nodes[i];
      var p = positions[n.id];
      if (!p) continue;
      var st = nodeStyle(n);

      c.save();
      c.globalAlpha = st.alpha;

      // Glow halo for lit/dangerous rooms. The vault's glow pulses on a gentle
      // sine so it reads as the beating heart of the house.
      if (st.glow) {
        var blur = 14;
        if (st.pulse) blur = 10 + 10 * (0.5 + 0.5 * Math.sin(pulse));
        c.shadowColor = st.glow;
        c.shadowBlur = blur;
      }

      roundRect(c, p.x, p.y, p.w, p.h, NODE_RADIUS);
      c.fillStyle = st.fill;
      c.fill();
      c.shadowBlur = 0;
      c.lineWidth = st.strokeW;
      c.strokeStyle = st.stroke;
      c.stroke();

      // Themed room name, centred. The vault and vuln rooms get a leading glyph.
      var glyph = '';
      if (n.isVault) glyph = '🩸 ';
      else if (n.hasVuln) glyph = '💀 ';

      c.fillStyle = st.label;
      c.font = "15px 'Creepster', cursive";
      c.textAlign = 'center';
      c.textBaseline = 'middle';
      c.fillText(glyph + n.name, p.cx, p.cy - 6, p.w - 12);

      // Secondary line: the real-security meaning of a weakness, or a short
      // state tag, so the themed/real pairing travels together in the view.
      var sub = '';
      if (n.breached) sub = 'breached';
      else if (n.isVault) sub = 'win condition';
      else if (n.hasVuln) sub = n.vulnReal || 'vulnerability';
      else if (n.revealed) sub = 'explored';
      else if (n.fogged) sub = 'fog';

      if (sub) {
        c.fillStyle = C.textDim;
        c.font = "10px 'JetBrains Mono', monospace";
        c.fillText(sub, p.cx, p.cy + 14, p.w - 12);
      }

      // A trap ward marker in the corner (Blue/neutral views only; Red never
      // sees traps, and the server has already stripped them from a Red view).
      if (n.trapped) {
        c.font = '14px sans-serif';
        c.textAlign = 'right';
        c.textBaseline = 'top';
        c.fillText('🪤', p.x + p.w - 6, p.y + 4);
      }

      c.restore();
    }
  }

  // drawActors paints each visible crew member's emoji marker at their node,
  // with a team-coloured glow. When several actors share a node they fan out
  // horizontally so markers do not overlap.
  function drawActors(c, state, positions) {
    // Group actors by their position node to spread co-located markers.
    var byPos = {};
    for (var i = 0; i < state.actors.length; i++) {
      var a = state.actors[i];
      if (!byPos[a.pos]) byPos[a.pos] = [];
      byPos[a.pos].push(a);
    }

    for (var pos in byPos) {
      if (!Object.prototype.hasOwnProperty.call(byPos, pos)) continue;
      var p = positions[pos];
      if (!p) continue;
      var group = byPos[pos];
      var spread = 22;
      var startX = p.cx - ((group.length - 1) * spread) / 2;

      for (var g = 0; g < group.length; g++) {
        var actor = group[g];
        var ax = startX + g * spread;
        var ay = p.y - 2; // perch the marker on the room's top edge

        c.save();
        var glow = actor.team === 'red' ? 'rgba(255,48,48,0.8)'
                 : actor.team === 'blue' ? 'rgba(68,170,255,0.8)'
                 : 'rgba(255,149,0,0.8)';
        c.shadowColor = glow;
        c.shadowBlur = 16;
        c.font = '20px sans-serif';
        c.textAlign = 'center';
        c.textBaseline = 'middle';
        c.fillText(actor.marker || '•', ax, ay);
        c.restore();
      }
    }
  }

  // ------------------------------------------------------------------------
  // Sizing: make the canvas backing store match its CSS box times the device
  // pixel ratio, so the plan is crisp on HiDPI displays. Returns the CSS-pixel
  // width/height the drawing code works in.
  // ------------------------------------------------------------------------
  function resizeCanvas() {
    if (!canvas) return { w: 0, h: 0 };
    var rect = canvas.getBoundingClientRect();
    var cssW = Math.max(1, Math.floor(rect.width));
    var cssH = Math.max(1, Math.floor(rect.height));
    var dpr = window.devicePixelRatio || 1;

    canvas.width = Math.floor(cssW * dpr);
    canvas.height = Math.floor(cssH * dpr);

    ctx.setTransform(dpr, 0, 0, dpr, 0, 0); // draw in CSS pixels
    ctx.canvas._cssW = cssW;
    ctx.canvas._cssH = cssH;
    return { w: cssW, h: cssH };
  }

  // ------------------------------------------------------------------------
  // Paint one frame of the given RenderState. `pulse` is a time phase (radians)
  // used to animate the vault glow; a static single draw passes 0.
  // ------------------------------------------------------------------------
  function paint(state, pulse) {
    if (!canvas || !ctx || !state) return;
    var size = resizeCanvas();
    var cssW = size.w;
    var cssH = size.h;

    // Clear to the manor's near-black backdrop.
    ctx.fillStyle = C.bg;
    ctx.fillRect(0, 0, cssW, cssH);

    var lay = layout(state, cssW, cssH);
    drawBands(ctx, lay.bands);
    drawEdges(ctx, state, lay.positions);     // corridors first (under rooms)
    drawNodes(ctx, state, lay.positions, pulse);
    drawActors(ctx, state, lay.positions);    // markers on top
  }

  // ------------------------------------------------------------------------
  // Animation loop: redraws so the vault pulse animates. It is cheap (one
  // manor, a handful of rooms) and stops nothing else; if reduced motion is
  // preferred we still draw once but skip the loop.
  // ------------------------------------------------------------------------
  var rafId = null;
  function startLoop() {
    var reduce = window.matchMedia &&
      window.matchMedia('(prefers-reduced-motion: reduce)').matches;

    if (reduce) {
      paint(lastState, 0);
      return;
    }

    function frame(ts) {
      // ~0.9 Hz pulse; ts is the rAF clock (purely cosmetic UI timing, not the
      // deterministic engine clock).
      var pulse = (ts || 0) / 1000 * Math.PI * 0.9;
      paint(lastState, pulse);
      rafId = window.requestAnimationFrame(frame);
    }
    if (rafId !== null) window.cancelAnimationFrame(rafId);
    rafId = window.requestAnimationFrame(frame);
  }

  // ------------------------------------------------------------------------
  // Public seam: redraw from a given RenderState. Task 13.2 calls this with
  // live state pushed over SSE; task 13.1 calls it once with the embedded
  // state. Also updates the header badges so a live push keeps them in sync.
  // ------------------------------------------------------------------------
  window.renderManor = function (state) {
    if (!state) return;
    lastState = state;
    syncHeader(state);
    paint(lastState, 0);
  };

  // syncHeader mirrors night/turn/theme into the header spans the template
  // exposes (#hdr-night, #hdr-turn, #hdr-theme), so a live state push updates
  // the chrome as well as the map.
  function syncHeader(state) {
    setText('hdr-night', state.night);
    setText('hdr-turn', state.turn);
    setText('hdr-theme', state.theme);
  }

  function setText(id, value) {
    var el = document.getElementById(id);
    if (el && value !== undefined && value !== null && value !== '') {
      el.textContent = value;
    }
  }

  // ------------------------------------------------------------------------
  // Boot: parse the embedded state, wire the canvas, and draw. No network call
  // happens here — the state is inline in the page.
  // ------------------------------------------------------------------------
  function boot() {
    canvas = document.getElementById('manor-canvas');
    if (!canvas || !canvas.getContext) return;
    ctx = canvas.getContext('2d');

    var stateEl = document.getElementById('manor-state');
    var state = null;
    if (stateEl) {
      try {
        state = JSON.parse(stateEl.textContent || '{}');
      } catch (err) {
        // A malformed embedded payload is a server bug; fail soft with an empty
        // manor rather than throwing and blanking the page.
        state = { nodes: [], edges: [], actors: [], legend: [] };
      }
    }
    // Defensive defaults so the painter never dereferences undefined arrays.
    state = state || {};
    state.nodes = state.nodes || [];
    state.edges = state.edges || [];
    state.actors = state.actors || [];

    lastState = state;
    syncHeader(state);

    // Redraw on resize so the plan always fills its column.
    window.addEventListener('resize', function () {
      paint(lastState, 0);
    });

    // Initial draw + cosmetic pulse loop.
    startLoop();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', boot);
  } else {
    boot();
  }
})();
