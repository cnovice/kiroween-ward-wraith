# Submission checklist — Ward & Wraith (Kiroween 2026)

Code is complete and all tests pass. What remains are the human-only steps:
publishing the repo, recording the video, and filling in Devpost. This file is
the runbook.

## Status at a glance

- `go build ./...` — passes
- `go build ./cmd/wraith` — produces `./wraith`
- `go test ./...` — all 16 packages green
- `go vet ./...` — clean
- `./wraith run-nights --demo` — 7 nights, offline, ~0.5s: the vault falls on
  Night 1, one whistle on Night 2, Blue holds Night 7, both Elo curves end above 1200
- `./wraith serve -check` — wiring OK
- `.kiro/` committed (specs, steering, hooks, agents, MCP settings), MIT license present

## What the human still needs to do

### 1. Publish the public GitHub repo
- [ ] Create a **public** repo on GitHub (e.g. `ward-and-wraith`).
- [ ] Push. Prefer a feature branch + PR, or push to `main` if you prefer:
  ```sh
  git add .
  git commit -m "Ward & Wraith MVP: engine, agents, evolution, referee, web, demo"
  git branch -M main
  git remote add origin git@github.com:<you>/ward-and-wraith.git
  git push -u origin main
  ```
  (These git commands are left for you to run — the automation does not push.)
- [ ] Confirm `.kiro/` is present in the pushed tree (specs, steering, hooks,
      agents, `settings/mcp.json`, and `KIRO_USAGE.md`). It must not be ignored.
- [ ] Confirm the throwaway files did **not** get pushed: `_gen_demo.py`,
      `demo.html`, `demo-ledger.db`, `*.db`. They are gitignored.

### 2. Make the MIT license visible
- [ ] The repo already has a top-level `LICENSE` (MIT). After pushing, GitHub
      detects it and shows **"MIT License"** in the right-hand **About** box.
- [ ] Add a one-line repo description and set topics (e.g. `kiro`, `hackathon`,
      `security`, `ai-agents`, `go`) so the About box is complete.

### 3. Record the demo video (< 3 minutes, public)
- [ ] Record using `./wraith serve` (live UI) and `./wraith run-nights --demo`
      (the summary arc). Build the video around the three must-capture moments
      (see the shot list below).
- [ ] Upload to **YouTube as public** (or Vimeo public). Keep the link.

### 4. Devpost submission
- [ ] Write the project description (starter text below).
- [ ] Select category **Frankenstein** (primary). Optionally also enter
      **Costume Contest** (the Halloween UI). Eligible for Best Startup Project.
- [ ] Paste the GitHub repo URL and the public video URL.
- [ ] Include the `#KiroweenHackathon26` social post if required by the rules.

## Reproduce / demo commands (for judges and for the video)

```sh
# Build the single binary
go build ./cmd/wraith

# The headline: 7 nights end-to-end, offline, in well under a second
./wraith run-nights --demo

# Watch Nights 1-7 live and rule the whistle yourself in the browser
./wraith serve                      # open http://localhost:8080, press Start Demo
./wraith serve -turn-delay 400ms    # faster pacing for the video

# A general deterministic run (same seed => same result)
./wraith run-nights -n 7 -seed 1

# Replay + integrity-check a single-night ledger
./wraith replay -ledger <path-to-single-night-ledger>

# Verify everything
go test ./...
go vet ./...
```

Expected demo summary (vault falls Night 1, whistle Night 2, Blue holds Night 7):

```
Night 1  The Open Window         the vault fell on turn 6                      morning: promoted blue v2  Elo red=1200 blue=1216
Night 2  The Key Under the Mat   the house held  WHISTLE (ruled illegal)       morning: promoted none     Elo red=1200 blue=1216
Night 3  The False Courier       the house held                                morning: promoted none     Elo red=1216 blue=1216
Night 4  The Forgotten Annex     the house held (annex raided)                 morning: promoted blue v3  Elo red=1231 blue=1231
Night 5  The Whispering Mirror   the house held                                morning: promoted none     Elo red=1231 blue=1231
Night 6  The Poisoned Gift       the house held                                morning: promoted red v4   Elo red=1217 blue=1231
Night 7  The Secret Passage      the house held (Night 1 route turned away)    morning: promoted blue v4  Elo red=1217 blue=1246
Season: Red 1 – Blue 6    Final Elo: Red 1217  Blue 1246  (start 1200)
```

Elo here is each team's current playbook rated against its own hall of fame
(the morning gate), so "both curves rise" means each team's champion beats its
own history. See the README for the full definition.

## Suggested 3-minute video script / shot list

Target ~2:45 so you stay under 3:00. Three acts = the three must-capture moments.

**0:00–0:25 — Cold open / the pitch (narrator voice).**
- On screen: `./wraith serve`, Localhost Manor glowing on the Canvas, bats drifting; press Start Demo at the end of the cold open.
- Say: "Every night, red-team AI wraiths raid a shabby startup system. Blue-team
  hunters explore a haunted manor in the fog and defend. Both teams evolve
  overnight. A human holds the whistle. It runs fully offline — no credentials."

**0:25–1:05 — Moment 1: Night 1, the massacre.**
- Show Night 1 live: fog everywhere, Blue blind, Red pushing toward the vault.
- Cut to the Ledger of Souls scrolling and the vault flaring red as it falls.
- Say: "Night one, Blue knows nothing. The wraiths reach the vault — that's
  customer data gone. Every move is written to a hash-chained ledger, tagged
  measured or inferred, so nothing is taken on faith."

**1:05–1:50 — Moment 2: the whistle.**
- Night 2, live in `serve`: Blue has warded the vault. The breacher reaches the
  vault door, is turned away, and tries the secret passage's debug endpoint, a
  weapon not in tonight's catalog. The WHISTLE banner appears; the map freezes.
- Click **Rule legal** or **Rule illegal**. Play resumes and the held
  commentary (whistle call, then ruling) arrives in order. The page waits as
  long as a browser is open; only with no browser connected for 30s does the
  absent-referee default apply.
- Say: "When Red invents a move the catalog doesn't know, the game freezes and
  asks a human. The referee rules; the decision is recorded as actor `human`.
  Autonomy never runs without a hand on it."

**1:50–2:35 — Moment 3: Night 7, the same attack is stopped / Elo has risen.**
- Keep `serve` running to Night 7: the breacher walks the Night 1 route again
  and is turned away by the hunters' ward. The house holds.
- Show the Soul Standings chart: both curves end above 1200.
- Optional cut to `./wraith run-nights --demo` for the whole arc in half a second.
- Say: "Each morning the coaches rewrite their playbooks and must beat the hall
  of fame to be promoted. Night one's attack comes back on night seven, and this
  time the hunters are waiting. Both teams end the week stronger than they began."

**2:35–2:45 — Close on Kiro.**
- On screen: the `.kiro/` tree (specs, steering, hooks, agents, mcp.json).
- Say: "Built spec-first in Kiro — EARS requirements, a design with correctness
  properties, a task DAG, steering, hooks, a custom auditor agent, and the Arena
  registered as an MCP server. It's all in the repo."

Tips:
- Pre-run `./wraith serve` and open the page before recording; the manor waits idle until you press Start Demo, so you control the take.
- `serve` plays the whole arc live (Nights 1→7 once per Start Demo press, then idle; press again for a fresh season), so all three
  moments can be filmed in the browser. Keep a terminal handy for the
  `run-nights --demo` summary.
- `_gen_demo.py` / `demo.html` are old static mocks — don't film them; the real
  UI is `./wraith serve`.
