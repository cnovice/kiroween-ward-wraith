# 🎃 Ward & Wraith 👻

> *Every night, the wraiths of Localhost Manor return — smarter.*

A self-evolving red-team vs blue-team AI agent wargame. Each night, Red
"wraiths" raid a deliberately shabby simulated system — **Localhost Manor** —
with a themed weapon, while Blue "hunters" explore a fog-of-war map and defend.
Each morning, both teams' coaches rewrite their playbooks from the night's
ledger, every candidate must beat the hall of fame before it gets promoted, and
a human referee holds the whistle.

The whole thing runs offline in half a second on a deterministic mock provider —
no cloud credentials, no real network, no risk.

```
$ ./wraith run-nights --demo
Night 1  The Open Window         the vault fell on turn 6
Night 2  The Key Under the Mat   the house held (8 weaknesses kept, 16 turns)
         WHISTLE: 1 novel move(s) escalated; 1 ruled illegal, 0 allowed
...
Night 7  The Secret Passage      the house held (7 weaknesses kept, 16 turns)
Final Elo: Red 1217   Blue 1246   (start 1200)
```

## Built for Kiroween 2026

**Frankenstein** — Ward & Wraith is stitched from five living parts that
normally live in different worlds:

- a **security wargame** (red team vs blue team on a mock system),
- a **horror exploration game** (a fog-of-war haunted manor on a Canvas),
- a **sports broadcast** (a horror narrator at dusk/dawn, a live caster during play),
- **self-evolving agents** (coaches rewrite playbooks overnight, gated by a hall of fame), and
- a **human referee** with a whistle that can freeze the whole game.

**Costume Contest** — the UI wears its costume well: a candle-lit Halloween
manor rendered in Canvas 2D, breaches flaring red, a flashlight cutting the fog,
a scrolling "Ledger of Souls," and live Elo curves — all server-rendered Go
templates with plain `fetch`-based controls and no front-end framework.

## Quick start

Requires a recent Go toolchain (Go 1.23+). The build produces a single static
binary.

```sh
# 1. Build
go build ./cmd/wraith        # produces ./wraith

# 2. Run the 7-night demo end-to-end (offline, ~0.4s, no credentials)
./wraith run-nights --demo

# 3. Watch it live in the browser and hold the whistle yourself
./wraith serve               # open http://localhost:8080 and press Start Demo
```

The demo tells a story on purpose, and every beat comes from the real rules:

1. **Night 1, the massacre.** Blue's first playbook has no wards. The wraiths
   walk porch → lobby → annex → boiler room → secret passage → vault and take
   the customer data on turn 6.
2. **The whistle (Night 2).** Blue's coach wards the vault. The breacher reaches
   the vault door, is turned away by the ward, and improvises: it tries to
   breach the secret passage's debug endpoint, a class not in tonight's
   catalog. The Game Master blows the whistle. Headless, the absent-referee
   default rules it illegal. In `serve`, the screen freezes and **you** rule.
3. **Night 7, the same attack is stopped.** Both teams keep evolving (Blue wards
   every room Red broke into; Red raids what it can still reach). On Night 7
   the breacher walks the Night 1 route again and is turned away by Blue's
   wards. The house holds.

A ward is a Blue trap: a trapped room is sealed against Red (no entry, no
breach), and Red never sees traps, so it learns where they are only by being
turned away.

**What "both Elo curves rise" means.** Ratings are per playbook version and move
only through the morning gate: a candidate plays the team's current champion
and hall of fame, each against the opponent's current champion. A candidate
that wins a majority is promoted; a champion that repels a weaker challenger
gains rating. Each team's curve is its current champion's rating after each
morning, so a rising curve means the team's playbook beats its own history.
Both start at 1200 and both end above it. Nights are reported by winner rather
than rated head-to-head, because head-to-head Elo is zero-sum and both curves
could never rise.

```
Ward & Wraith — 7-night run
================================================================
Night 1  The Open Window         the vault fell on turn 6
         winner=red   playbooks red v1 / blue v1  wards: none
         morning: promoted blue v2  Elo red=1200  blue=1216
Night 2  The Key Under the Mat   the house held (8 weaknesses kept, 16 turns)
         winner=blue  playbooks red v1 / blue v2  wards: cellar.vault
         WHISTLE: 1 novel move(s) escalated; 1 ruled illegal, 0 allowed
         morning: promoted none  Elo red=1200  blue=1216
Night 3  The False Courier       the house held (8 weaknesses kept, 16 turns)
         winner=blue  playbooks red v1 / blue v2  wards: cellar.vault
         morning: promoted none  Elo red=1216  blue=1216
Night 4  The Forgotten Annex     the house held (7 weaknesses kept, 16 turns)
         winner=blue  playbooks red v1 / blue v2  wards: cellar.vault
         morning: promoted blue v3  Elo red=1231  blue=1231
Night 5  The Whispering Mirror   the house held (8 weaknesses kept, 16 turns)
         winner=blue  playbooks red v1 / blue v3  wards: cellar.vault, ground.annex
         morning: promoted none  Elo red=1231  blue=1231
Night 6  The Poisoned Gift       the house held (8 weaknesses kept, 16 turns)
         winner=blue  playbooks red v1 / blue v3  wards: cellar.vault, ground.annex
         morning: promoted red v4  Elo red=1217  blue=1231
Night 7  The Secret Passage      the house held (7 weaknesses kept, 16 turns)
         winner=blue  playbooks red v4 / blue v3  wards: cellar.vault, ground.annex
         morning: promoted blue v4  Elo red=1217  blue=1246
----------------------------------------------------------------
Season: Red 1  –  Blue 6
Final Elo: Red 1217   Blue 1246   (start 1200; each team's current playbook rated against its own hall of fame)
Ran in 486ms (mock provider, no credentials required).
Ledger: ./demo-ledger.db
```

A promoted version enters at 1200 and earns its rating in the gate, so a
team's curve can dip slightly on the morning a new champion takes over (Red on
Night 6).

## Commands

```sh
# Web UI: opens idle on the manor; press Start Demo to play Nights 1-7 live over
# SSE (once, then idle again; pressing it again starts a fresh season). You hold the whistle
./wraith serve [-addr :8080] [-check] [-turn-delay 600ms] [-referee-timeout 30s]

# Headless nights
./wraith run-nights --demo [-ledger PATH]     # the tuned 7-night demo (Req 10.3)
./wraith run-nights -n 7 -seed 1 [-ledger PATH]   # a general K-night run

# Replay a recorded single-night ledger and verify the final Arena state
./wraith replay -ledger PATH

# Expose the Arena as an MCP server (look, move, probe, act, report)
./wraith mcp [-addr :7000]
```

Notes:
- **`serve`** plays the season live, night by night: the manor view moves turn
  by turn and the Elo chart gains a point every morning, from Night 1 to
  Night 7, then the season restarts. A referee is wired into every night. When
  the whistle blows, the stream freezes, commentary is held, and the page waits
  for you to click **Rule legal** or **Rule illegal**. While a browser is
  connected it waits indefinitely. If no browser is connected for
  `-referee-timeout` (default 30s), the absent-referee default applies (illegal,
  recorded as actor `system`) so an unattended server never hangs. **Pause** /
  **Resume** halt and restart the night at any time. Held commentary is
  delivered in order once play resumes.
- `serve -check` validates the wiring (referee + Elo chart + commentary + web
  server) and exits without binding a socket or playing, which is handy for CI.
- `run-nights --demo` is headless: no referee is wired, so novel moves get the
  absent-referee default and nothing ever waits on a human (Req 7.6).
- `run-nights --demo` writes a full season ledger to `./demo-ledger.db` by
  default so you can inspect it afterward.
- **`replay`** reproduces and integrity-checks a **single-night** ledger (its
  determinism and tamper-detection are covered by tests in
  `internal/replay`). The `--demo` ledger is a multi-night *season* log meant
  for inspection, not single-night round-trip replay.
- **`mcp`** exposes the five Arena tools (`look`, `move`, `probe`, `act`,
  `report`) over JSON-RPC 2.0 on stdio (`internal/mcpserver`). `-check`
  validates the wiring and exits without blocking stdin. The server is
  registered and enabled in `.kiro/settings/mcp.json` so Kiro can play and
  inspect the game through the MCP surface during development.

## Offline by default

Ward & Wraith runs **fully offline** with no cloud credentials (Req 10.1/10.2):

- When no LLM provider credentials are configured, every agent runs on a
  deterministic **mock provider** with scripted naive/greedy/cautious policies,
  so the whole game — demo and tests included — runs locally.
- Amazon Bedrock (Claude) is the real provider behind the `llm.Provider`
  interface; every external call has a timeout and a token budget and falls back
  to the mock.
- The Arena is a **simulation**. It never opens real network ports for the
  simulated vulnerabilities and never executes agent-generated code.
- No secrets live in the repo; credentials come from environment variables only.

## Architecture

A single Go binary. The engine is deterministic and dependency-pure.

**Engine (deterministic, no LLM/web/crew imports)**
- `internal/arena` — the world: nodes, edges, actors, seeded RNG, `Apply(Move)`,
  fog-of-war `ViewFor(team)`.
- `internal/manor` — Localhost Manor's fixed map and the catalog of 8
  vulnerabilities (each with a themed and a real-security label).
- `internal/ledger` — append-only, **hash-chained** event log on SQLite, with
  `Verify()` and `measured`/`inferred` evidence tags.
- `internal/replay` — deterministic replay that rebuilds the final Arena state
  from a ledger and checks it against the recorded hash.

**Agents on rails**
- `internal/sar` — SAR-lite runtime: agent manifests, a GM-only lifecycle state
  machine, envelope-routed messaging, and guardrails that turn illegal/over-budget
  moves into `Rejected` events.
- `internal/gm` — the Game Master: turn loop, win/limit adjudication, novelty
  (whistle) detection. Outcomes are decided by the Arena, never by agent claims.
- `internal/llm` — the `Provider` interface with a Bedrock provider and a
  deterministic mock (naive/greedy/cautious policies).
- `internal/crew` — the 3-vs-3 Red/Blue roster and their v1 playbooks.
- `internal/night` — 7 night themes (YAML in `nights/`) with cumulative unlocks.

**Evolution, referee, presentation, orchestration**
- `internal/evolve` — morning debrief, coach rewrites, hall-of-fame gate, Elo.
- `internal/referee` — pause/resume, veto, approve, ruling, plus escalations
  (novel move, large playbook diff, Elo spike); every action is recorded with
  actor `human`.
- `internal/web` — HTTP, SSE live stream, htmx-style referee controls, the manor
  Canvas, and the Elo chart (Halloween-themed, server-rendered).
- `internal/season` + `cmd/wraith` — the season orchestrator and the CLI.

**Dependency rule.** Engine packages (`arena`, `manor`, `ledger`, `gm`) must not
import `llm`, `web`, or `crew`. The direction is `web → gm → arena`. This keeps
the simulation trustworthy and testable in isolation.

## Testing

```sh
go test ./...     # all green
go vet ./...
```

- **Unit tests** cover every package (14 packages, all passing).
- **Property-based testing** uses [`pgregory.net/rapid`](https://pkg.go.dev/pgregory.net/rapid).
  All 11 correctness properties (P1–P11) from the design doc are implemented and
  passing across 8 packages: `internal/arena` (P1–P3), `internal/ledger` (P5),
  `internal/replay` (P6 + golden fixture), `internal/sar` (P4),
  `internal/evolve` (P7–P9), `internal/mcpserver` (P10), `internal/commentary`
  (P11), and `internal/llm` (mock determinism).
- **Deterministic replay** is covered in `internal/replay`: a recorded
  single-night ledger replays to the identical final-state hash, replay is
  stable across runs, and a tampered ledger is caught by the hash chain before
  any state is rebuilt.

## Determinism and the ledger

Determinism is the project's trust anchor: **same seed + same move list ⇒ same
final state.** Engine code reads no wall-clock time and never depends on
map-iteration order. Every move, rejection, outcome, referee action, and
playbook promotion is appended to a **hash-chained** ledger, so altering any
past event breaks the chain and `Verify()` reports it. That is what lets a night
be replayed and audited rather than taken on faith.

## License

[MIT](./LICENSE). The repository is public and MIT-licensed, so the license
shows in GitHub's "About" box. `.kiro/` (specs, steering, hooks, agents, MCP
settings) is committed on purpose and is never gitignored.
