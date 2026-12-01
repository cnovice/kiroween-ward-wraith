# Implementation Plan — Ward & Wraith MVP

Target: submission 2026-12-04. Week markers are guidance for a solo builder.

## Week 1 — Engine you can trust

- [x] 1. Project skeleton
  - Go module, `cmd/wraith` with subcommands `serve | run-nights | replay | mcp`, MIT license, README stub
  - Add `pgregory.net/rapid` and pure-Go SQLite driver
  - Add `.gitignore` covering `.env`, `*.env`, `.env.local`, `*.pem`, `*.key` and Go build artifacts (`/bin`, `/dist`, `*.test`)
  - _Requirements: 10.1_

- [x] 2. Arena core
  - [x] 2.1 World, nodes, edges, actors, seeded RNG; `Apply(Move)` and `ViewFor(team)`
    - _Requirements: 1.1, 1.3, 1.4, 3.1_
  - [x]* 2.2 Property test P1 Determinism
  - [x]* 2.3 Property test P2 Reachability
  - [x]* 2.4 Property test P3 Fog integrity

- [x] 3. Localhost Manor map + vulnerability catalog (all 8 vulnerabilities, themed + real labels)
  - _Requirements: 1.1, 1.2_

- [x] 4. Ledger
  - [x] 4.1 Hash-chained append-only store on SQLite with `Verify()`
    - _Requirements: 4.1, 4.2, 4.3_
  - [x]* 4.2 Property test P5 Ledger chain
  - [x] 4.3 Replay command reproducing final state hash
    - _Requirements: 4.4_
  - [x]* 4.4 Property test P6 Replay + golden ledger in `testdata/`

## Week 2 — Agents on rails

- [x] 5. SAR-lite runtime
  - [x] 5.1 Manifest, lifecycle state machine (GM-only transitions), envelopes
    - Enforce that lifecycle transitions only occur in response to a GM-initiated transition event (Req 2.2 is event-triggered, not a background poll)
    - Enforce that all agent-to-agent communication is routed through GM envelopes at all times; no direct channel may exist at any point during a session (Req 2.3)
    - _Requirements: 2.1, 2.2, 2.3_
  - [x] 5.2 Guardrails: allowed moves, budget, rate limit → `Rejected` events
    - _Requirements: 2.4, 2.5_
  - [x]* 5.3 Property test P4 Guardrail closure

- [x] 6. Game Master turn loop, win/limit conditions, novelty detection
  - _Requirements: 3.1, 3.2, 3.3_

- [x] 7. LLM provider interface with Bedrock + mock (scripted naive/greedy/cautious policies)
  - _Requirements: 10.1_

- [x] 8. Arena MCP server (`look`, `move`, `probe`, `act`, `report`) + `.kiro/settings/mcp.json` registration
  - Implement a tool-set registry check: on server startup and on every tool registration event, verify the registered tool list is exactly `{look, move, probe, act, report}` — no more, no fewer
  - WHEN any tool beyond these five is registered, THE MCP server SHALL mark the night outcome as invalid and append an `InvalidNight` event to the ledger before halting the MCP server
  - The check must run both at startup (static validation) and dynamically if the tool registry can change at runtime
  - _Requirements: 3.4_
  - [x]* 8.1 Property test P10 MCP tool-set closure

- [x] 9. Red and Blue crews (3 roles each) with v1 playbooks
  - _Requirements: 2.1, 3.4_

- [x] 10. Night themes: 5+ YAML definitions with cumulative unlocks
  - _Requirements: 5.1, 5.2, 5.3_

## Week 3 — Evolution and the whistle

- [x] 11. Morning loop
  - [x] 11.1 Debrief summaries per team
    - _Requirements: 6.1_
  - [x] 11.2 Coach agents produce candidate playbooks (immutable files)
    - _Requirements: 6.2, 6.4_
  - [x] 11.3 Gate vs current + hall of fame; promotion events
    - _Requirements: 6.3_
  - [x] 11.4 Elo per team version
    - _Requirements: 6.5_
  - [x]* 11.5 Property tests P7 Promotion safety, P8 Immutability, P9 Elo conservation

- [x] 12. Referee
  - [x] 12.1 PAUSE/RESUME, VETO, APPROVE, RULING + ledger actor `human`
    - PAUSE must suspend both the GM turn loop and the SSE event stream (no events delivered to clients while paused); RESUME must restart both atomically
    - Whistle-triggered pauses (novel move, large diff, Elo spike) must also fully halt the SSE stream, not merely freeze the rendered view
    - _Requirements: 7.1, 7.2, 7.7, 8.4_
  - [x] 12.2 Escalations: novel move, large diff, Elo spike; absent-referee defaults
    - _Requirements: 7.3, 7.4, 7.5, 7.6_

## Week 4 — Make it watchable

- [x] 13. Web UI
  - [x] 13.1 Manor canvas: floor plan, fog, flashlight, breaches
    - _Requirements: 8.1_
  - [x] 13.2 SSE live stream + htmx referee controls + whistle freeze
    - The SSE `/events` endpoint must buffer and withhold all events while the GM is in PAUSED state; events are not discarded — they are held server-side and flushed only after RESUME
    - The rendered view freezes as a consequence of no new events arriving; there is no separate client-side freeze mechanism
    - Referee control endpoints (`POST /referee/{action}`) must remain reachable while the stream is paused so the referee can issue a ruling
    - _Requirements: 8.2, 8.4_
  - [x] 13.3 Elo chart
    - _Requirements: 8.3_

- [x] 14. Commentary: narrator + caster with themed/real pairs, templated fallback, queue-and-resume on whistle
  - Implement a commentary queue: when a whistle fires, any in-progress or pending narrator/caster lines are enqueued rather than dropped or silenced
  - WHEN the referee issues a ruling and the night resumes, THE system SHALL drain the queue in order, delivering all held lines before resuming live commentary
  - Ensure commentary lines produced during the paused interval (e.g. the RULING itself) are also appended to the queue and delivered in sequence
  - Do NOT implement simple suppression (discarding queued lines) — queue-and-resume is required by Req 9.4
  - _Requirements: 9.1, 9.2, 9.3, 9.4_
  - [x]* 14.1 Property test P11 Commentary queue integrity

- [x] 15. Demo mode: 7 nights end-to-end under 5 minutes, no credentials required
  - _Requirements: 10.1, 10.2, 10.3_

- [x] 16. Submission package
  - Public GitHub repo with visible license, `.kiro/` committed
  - Kiro usage write-up (specs, steering, hooks, custom agents, MCP, PBT)
  - Blog post + #KiroweenHackathon26 social post
  - 3-minute video built around the three must-capture moments
  - _Requirements: 10.3_

- [x] 22. Video-ready demo: serve plays the three must-capture moments with a live human whistle
  - wraith serve stays the offline mock-provider demo (no live Bedrock path added); it shows Night 1 massacre, then the whistle, then Night 7 stopped, then loops
  - Night 1 massacre: the demo Night 1 ends with the vault falling (Blue has no playbook yet); update the tuned demo arc and run-nights --demo output; 7 nights stay under 1s and deterministic; keep golden/replay tests green (regenerate golden only if the arc intentionally changes)
  - The whistle: the served demo wires a referee; Red plays a move not in the catalog, the Hub freezes, and the UI waits for a human RULING/approve/veto (no auto-default while a human is connected; documented timeout fallback so headless run-nights --demo never blocks); queued commentary resumes in order (P11)
  - Night 7 stopped: the attack that took the vault on Night 1 is blocked by the evolved Blue playbook; both Elo curves rise
  - Manor view and Elo chart reflect the whole arc Night 1 to Night 7, not only a replay of the last night
  - run-nights --demo (headless) keeps absent-referee defaults (Req 7.6)
  - Engine rules unchanged: arena/manor/ledger/gm never import llm/web/crew; no wall-clock in engine code; illegal input becomes Rejected events
  - Update README.md and SUBMISSION.md run instructions
  - Do NOT run any git command (no add, commit, push, stash)
  - _Requirements: 7.1, 7.6, 8.4, 9.4, 10.3_

- [x] 23. Start Demo button: serve waits idle until a human starts the season
  - wraith serve no longer starts Night 1 on launch; it shows the opening manor (Night 1, turn 0) and a Start Demo button
  - Pressing Start Demo (POST from the web UI) starts the 7-night season; the button is disabled or hidden while a season runs
  - When the season ends the server returns to idle with the button shown again (no automatic loop); pressing it again starts a fresh season (Elo chart and versions reset)
  - Repeated or concurrent presses never start two seasons
  - Headless run-nights --demo is unchanged
  - Update tests that assumed autostart, plus README.md and SUBMISSION.md
  - Do NOT run any git command
  - _Requirements: 8.1, 10.3_

## Stretch
- [ ]* 17. Narrator/caster voice
- [ ]* 18. Playbook diff view in UI
- [ ]* 19. Referee INJECT scenarios
- [ ]* 20. Custom maps ("bring your own system")
- [ ]* 21. Kiro Crew app wrapper in a separate repo (nightly cron = nights)

## Notes

- Tasks marked with `*` are optional and can be skipped for faster MVP
- Each task references specific requirements for traceability
- Checkpoints ensure incremental validation
- Property tests P1–P9 map directly to the design's Correctness Properties section
- P10 (MCP tool-set closure) and P11 (commentary queue integrity) are new properties added to cover the refined Req 3.4 and Req 9.4 invariants respectively

## New Properties Reference

The following properties extend the design document's Correctness Properties section:

**P10 MCP tool-set closure** — For any MCP server instance, the set of registered tools is always exactly `{look, move, probe, act, report}`; registering any additional tool causes `InvalidNight` to be recorded and the server to halt. *(Req 3.4)*

**P11 Commentary queue integrity** — For any whistle event followed by a RULING, every commentary line enqueued during the pause is delivered after resume, in the order it was enqueued, with no lines dropped. *(Req 9.4)*

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "tasks": ["1"] },
    { "id": 1, "tasks": ["2.1", "4.1", "4.3"] },
    { "id": 2, "tasks": ["2.2", "2.3", "2.4", "3", "4.2", "4.4"] },
    { "id": 3, "tasks": ["5.1", "6", "7"] },
    { "id": 4, "tasks": ["5.2", "5.3", "8", "9", "10"] },
    { "id": 5, "tasks": ["8.1", "11.1", "11.2", "11.3", "11.4"] },
    { "id": 6, "tasks": ["11.5", "12.1", "12.2"] },
    { "id": 7, "tasks": ["13.1", "13.2", "13.3", "14"] },
    { "id": 8, "tasks": ["14.1", "15"] },
    { "id": 9, "tasks": ["16"] },
    { "id": 10, "tasks": ["22"] },
    { "id": 11, "tasks": ["23"] }
  ]
}
```
