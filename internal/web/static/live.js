/* live.js — Ward & Wraith live stream + referee controls (task 13.2).
 *
 * Vanilla JavaScript, no framework, no CDN. Two jobs:
 *
 *   1. Open an EventSource to /events and, on each message, parse the SSE
 *      envelope and hand its .state to window.renderManor (exposed by manor.js,
 *      task 13.1) so the canvas redraws live. The server withholds state frames
 *      while the referee's whistle is down (Req 8.4), so the view simply freezes
 *      — there is no client-side freeze; we only raise a banner so the audience
 *      knows why the map stopped moving.
 *
 *   2. Wire the referee control buttons. Each button carries a data-ref-action
 *      attribute naming the action; a click POSTs to /referee/{action} with
 *      plain fetch(). We use fetch rather than htmx so the single binary stays
 *      offline-safe (no CDN dependency) — the task explicitly allows this and
 *      it is the simplest correct wiring. These POSTs stay reachable while the
 *      stream is paused, which is exactly how the human un-pauses the night.
 *
 * SSE envelope shape (see internal/web/live.go):
 *   { state?: RenderState, paused: bool, whistlePending: bool }
 */

(function () {
  'use strict';

  // --- SSE live stream ------------------------------------------------------

  var source = null;

  function openStream() {
    if (!window.EventSource) return; // ancient browser: static page still works.

    source = new EventSource('/events');

    source.onmessage = function (ev) {
      var env;
      try {
        env = JSON.parse(ev.data);
      } catch (err) {
        return; // ignore a malformed frame rather than throwing.
      }
      // Reflect the whistle banner from the pause flags on every frame.
      setPaused(!!env.paused, !!env.whistlePending);
      setDemoRunning(!!env.demoRunning);
      // Redraw only when the frame carried a state (paused frames omit it).
      if (!env.paused) refreshCommentary();
      if (env.state && typeof window.renderManor === 'function') {
        window.renderManor(env.state);
        // Keep the Soul Standings chart in step with the running night (task
        // 13.3). refreshElo re-fetches /elo; it is a no-op if elo.js is absent.
        if (typeof window.refreshElo === 'function') {
          window.refreshElo();
        }
      }
    };

    source.onerror = function () {
      // EventSource auto-reconnects; nothing to do. If the connection is truly
      // gone the browser keeps retrying, which is the behaviour we want for a
      // long-running night.
    };
  }

  // --- commentary feed ------------------------------------------------------

  // lastSeq is the Seq of the newest commentary line shown. The server holds
  // lines while the whistle is down and releases them in order afterwards, so
  // polling "after lastSeq" always appends in delivery order.
  var lastSeq = 0;
  var fetching = false;

  function refreshCommentary() {
    if (fetching) return;
    fetching = true;
    fetch('/commentary?after=' + lastSeq, { headers: { Accept: 'application/json' } })
      .then(function (res) { return res.ok ? res.json() : []; })
      .then(function (lines) {
        var list = document.getElementById('commentary');
        if (!list || !lines) return;
        for (var i = 0; i < lines.length; i++) {
          var l = lines[i];
          if (l.seq <= lastSeq) continue;
          lastSeq = l.seq;
          var li = document.createElement('li');
          li.className = 'line line-' + l.role;
          li.title = l.real;
          li.textContent = 'N' + l.night + ' · ' + l.themed;
          list.insertBefore(li, list.firstChild);
        }
        while (list.children.length > 40) list.removeChild(list.lastChild);
      })
      .catch(function () { /* keep what is shown */ })
      .then(function () { fetching = false; });
  }

  // setPaused shows or hides the whistle banner. It does NOT freeze the canvas:
  // the freeze is a server-side consequence of withheld frames (Req 8.4). The
  // banner is purely informational.
  function setPaused(paused, whistlePending) {
    var banner = document.getElementById('whistle-banner');
    if (banner) banner.hidden = !paused;
    document.body.classList.toggle('is-paused', paused);
    document.body.classList.toggle('whistle-pending', !!whistlePending);
  }

  // --- referee controls -----------------------------------------------------

  function wireControls() {
    var bar = document.getElementById('referee-bar');
    if (!bar) return;

    var buttons = bar.querySelectorAll('[data-ref-action]');
    for (var i = 0; i < buttons.length; i++) {
      buttons[i].addEventListener('click', onRefClick);
    }
  }

  function onRefClick(ev) {
    var action = ev.currentTarget.getAttribute('data-ref-action');
    if (!action) return;
    postReferee(action);
  }

  // postReferee POSTs to /referee/{action} and reflects the outcome in the
  // status span. The map itself updates via the SSE stream (a resume/ruling
  // flushes the held state server-side), so we do not swap any DOM from the
  // response body — a 204 is expected and enough.
  function postReferee(action) {
    setStatus('… ' + action);
    fetch('/referee/' + action, {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' }
    }).then(function (res) {
      if (res.ok) {
        setStatus('✓ ' + action);
      } else {
        setStatus('✗ ' + action + ' (' + res.status + ')');
      }
    }).catch(function () {
      setStatus('✗ ' + action + ' (network)');
    });
  }

  // --- Start Demo button ----------------------------------------------------

  // setDemoRunning disables the Start Demo button while a season runs.
  function setDemoRunning(running) {
    var btn = document.getElementById('demo-start');
    if (btn) btn.disabled = !!running;
    document.body.classList.toggle('demo-running', !!running);
  }

  function wireDemo() {
    var btn = document.getElementById('demo-start');
    if (!btn) return;
    btn.addEventListener('click', function () {
      btn.disabled = true; // optimistic; the stream confirms the real state.
      fetch('/demo/start', { method: 'POST' }).then(function (res) {
        if (res.status !== 202 && res.status !== 409) btn.disabled = false;
      }).catch(function () { btn.disabled = false; });
    });
  }

  function setStatus(text) {
    var el = document.getElementById('ref-status');
    if (el) el.textContent = text;
  }

  // --- boot -----------------------------------------------------------------

  function boot() {
    wireControls();
    wireDemo();
    openStream();
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', boot);
  } else {
    boot();
  }
})();
