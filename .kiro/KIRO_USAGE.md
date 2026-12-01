# How Ward & Wraith was built with Kiro

This project was built spec-first with Kiro. Everything described here is in the
repo under `.kiro/` (which is committed, never gitignored) and is verifiable by
reading the files named below.

## Spec-driven development

The whole MVP is driven by one spec:
`.kiro/specs/ward-and-wraith-mvp/`.

- **`requirements.md`** — 10 requirements written as user stories with
  **EARS**-style acceptance criteria ("THE SYSTEM SHALL…", "WHEN… THE SYSTEM
  SHALL…", "WHERE… THE SYSTEM SHALL…"). They cover the Arena and Localhost Manor,
  the SAR-lite agent runtime, the Game Master and moves, the hash-chained ledger,
  nights and themed weapons, morning evolution, the human referee, visualization,
  commentary, and the offline/safety guarantees. Each criterion is numbered
  (e.g. Req 10.1/10.2/10.3 for offline + demo mode) so code and tasks can cite it.

- **`design.md`** — the architecture, data model, and a **Correctness
  Properties** section (P1–P9) that names the engine invariants to be checked
  with property-based tests, each mapped back to a requirement:
  - P1 Determinism (Req 1.3, 4.4), P2 Reachability (Req 3.1), P3 Fog integrity
    (Req 1.4), P4 Guardrail closure (Req 2.4), P5 Ledger chain, P6 Replay,
    P7 Promotion safety (Req 6.3), P8 Immutability (Req 6.4), P9 Elo
    conservation (Req 6.5).

- **`tasks.md`** — an implementation plan organized as a **task DAG** (see the
  "Task Dependency Graph" at the bottom, with waves 0–9). Tasks cite the
  requirements they satisfy, and optional tasks (property tests, stretch goals)
  are marked with `*`. The plan was executed task by task; this submission
  packaging is task 16, the final wave.

Honest status note: the engine property tests P1–P9 (tasks like 2.2–2.4, 4.2,
4.4, 5.3, 11.5) are the optional (`*`) tasks and are **not all implemented**.
The determinism and replay invariants are exercised today by targeted unit tests
and the replay tests in `internal/replay`; the remaining rapid properties stay
tracked in `tasks.md` rather than being claimed as done.

## Steering

`.kiro/steering/` holds three always-included steering docs (front matter
`inclusion: always`) that set the standards every task was held to:

- **`product.md`** — the product definition: the one-liner, the problem and
  target user, the core loop (Night → Morning → Gate → Whistle), the structural
  Halloween world mapping (rooms = services, vault = customer data), the
  Kiroween positioning, the non-goals, and the three must-capture demo moments.
- **`tech.md`** — the tech stack and constraints: Go single static binary,
  server-rendered templates + htmx + Canvas 2D + SSE, pure-Go SQLite, the
  `llm.Provider` interface with Bedrock + a mandatory deterministic mock, and
  the hard constraints (deterministic engine, timeouts/budgets on every LLM
  call, no secrets in the repo, public MIT repo, `.kiro/` never gitignored). It
  also records the Kiro-usage intent and a pre-existing-work disclosure.
- **`structure.md`** — the project layout and conventions: the package map, the
  **dependency rule** (engine packages `arena/manor/ledger/gm` must not import
  `llm/web/crew`; direction is `web → gm → arena`), typed IDs, `%w` error
  wrapping, "engine never panics on agent input — illegal moves become
  `Rejected` ledger events," and the immutable `playbooks/<team>/v<N>.md`
  convention.

## Hooks

`.kiro/hooks/engine-guard.json` (v1 JSON schema, PascalCase triggers) keeps the
engine honest automatically while Kiro works:

1. **Test engine on save** — `PostFileSave` matched to
   `internal/(arena|manor|ledger|gm|sar)/.*\.go$`: runs the engine's unit +
   property tests the moment a deterministic-engine file is edited.
2. **Verify after spec task** — `PostTaskExecution`: runs `go vet ./...`,
   `go test ./...`, and a golden replay so determinism can't silently break
   between tasks.
3. **Engine purity reminder** — `PreToolUse` matched to `write`: an
   `agent`-type reminder that fires before a file write, re-stating the
   dependency rule, the no-wall-clock / no-map-iteration-order determinism rules,
   and the "illegal input → Rejected event, never a panic" contract. (This hook
   fired during the submission-packaging work and was correctly treated as a
   no-op for documentation files.)

## Custom agents

`.kiro/agents/rules-auditor.md` defines a read-only reviewer dev-role agent:

- **rules-auditor** — never edits files; `tools: read, shell` with shell
  restricted to `go test`, `go vet`, and `grep`. It is scoped to the steering
  docs and `design.md`, and reports, for a change under review: which
  correctness properties (P1–P9) it could affect and whether a property test
  covers it; any determinism risk (wall-clock, map order, unseeded randomness);
  any dependency-direction violation (engine importing `llm/web/crew`); and any
  safety violation (real sockets, executing agent code, secrets in the repo).
  Findings are tagged `measured` or `inferred`.

The steering `tech.md` also references an "engine builder" dev role; the
rules-auditor is the agent definition committed in this repo.

## MCP

`.kiro/settings/mcp.json` registers the Arena as an MCP server so Kiro itself
can play/inspect the game during development:

```json
{
  "mcpServers": {
    "localhost-manor": {
      "command": "go",
      "args": ["run", "./cmd/wraith", "mcp", "--mode", "dev"],
      "disabled": true
    }
  }
}
```

It launches `wraith mcp` (which is designed to expose exactly the five Arena
tools `look`, `move`, `probe`, `act`, `report`). It is committed `disabled` in
the MVP because the `mcp` subcommand is a stub/stretch goal; the live game drives
the Arena directly through the Game Master today, and the registration is in
place for when the MCP surface is turned on.

## Property-based testing

Property-based testing uses [`pgregory.net/rapid`](https://pkg.go.dev/pgregory.net/rapid)
per the steering `tech.md`. In this MVP:

- `internal/llm/provider_test.go` — `TestMockDeterminismProperty` is a rapid
  property asserting the mock provider is deterministic across randomly drawn
  seeds and prompts (the foundation that makes the whole offline game and its
  tests reproducible).
- The engine invariants P1–P9 are specified in `design.md` and mapped to tasks;
  determinism and replay are additionally covered by the deterministic-replay
  and tamper-detection tests in `internal/replay/replay_test.go`
  (`TestReplayReproducesRecordedHash`, `TestReplayDeterministic`,
  `TestReplayTamperedLedgerFails`). The remaining rapid properties are tracked as
  the optional `*` tasks in `tasks.md`.

## Reproduce

```sh
go build ./cmd/wraith
./wraith run-nights --demo     # 7 nights offline, ~0.4s
./wraith serve                 # http://localhost:8080
go test ./...                  # all 14 packages green
go vet ./...
```
