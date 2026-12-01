// Package season is the headless multi-night runner that ties the whole Ward &
// Wraith stack together: the deterministic Arena, the SAR-lite agent runtime,
// the Game Master turn loop, the night-theme catalog and the morning evolution
// loop, all driven entirely by the offline mock provider. It is what
// `wraith run-nights` (and its `--demo` mode) calls, and what `wraith serve`
// drives live. It embodies Requirement 10.3: seven nights end-to-end, with mock
// agents, well under five minutes and with no cloud credentials required.
//
// # What a season is
//
// A Season runs N nights in sequence against ONE append-only ledger. Each night
// is a complete Localhost Manor night: a fresh SAR-lite registry with the full
// 3v3 crew, a manor World built for that night's seed with Blue's dusk wards,
// the night's theme and cumulative unlock set, and the demo crew policy
// (tactics.go) deciding every move offline. After each night a morning loop
// debriefs, lets each coach propose, derives each team's next playbook tactics
// from the autopsy, and gates every changed playbook against its own hall of
// fame (evolve.Gate) before promoting it.
//
// # The demo arc (the three must-capture moments)
//
//  1. Night 1 massacre. Blue's first playbook has no wards; the wraiths walk to
//     the vault and take it.
//  2. The whistle. The first time a wraith is turned away by a ward on a real
//     night (Night 2 in the demo), it improvises a breach whose class is not in
//     tonight's catalog. The GM escalates the novel move. Headless, the
//     absent-referee default rejects it (Req 7.6). In `serve`, the referee is
//     wired and a human rules while the Hub is frozen.
//  3. Night 7 stopped. The breacher walks the Night 1 route again and is
//     turned away by the wards Blue's evolved playbook placed.
//
// # What "both Elo curves rise" means here
//
// Ratings are per team version (Req 6.5) and are moved by gate matches: a
// candidate playbook plays its predecessors (the current champion and the hall
// of fame), each against the opponent's current champion, on the same seed. A
// candidate that wins a majority is promoted (Req 6.3); a champion that repels
// a weaker challenger gains rating. A team's curve is the rating of its CURRENT
// champion after each morning, so a rising curve means the team's playbook is
// stronger than its own history. Both teams start at 1200; the demo ends with
// both above it. The nights themselves are reported by winner, not rated
// head-to-head: head-to-head Elo is zero-sum, so both curves could never rise.
//
// # Determinism (Req 10.3 "end-to-end", and the engine's determinism rule)
//
// A headless season is a pure function of its Config. Per-night seeds derive
// from a single base seed (NightSeed), tactics derive from the ledger, and gate
// nights run on fixed seeds, so the same Config reproduces the same ledger,
// winners and ratings. The only wall-clock reads are the Elapsed measurement
// and, in `serve`, the live pacing hooks, which live in this layer and never
// feed engine state.
//
// # Offline and safe (Req 10.1, 10.2)
//
// Every night is driven by the deterministic mock crew; the runner never
// constructs a real LLM provider for play. The Arena is a pure in-memory
// simulation: nothing here opens a socket or executes agent text.
//
// # Dependency rules
//
// season sits at the top of the stack alongside cmd: it may import anything. No
// engine package imports season.
package season

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/crew"
	"ward-and-wraith/internal/evolve"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/llm"
	"ward-and-wraith/internal/night"
	"ward-and-wraith/internal/sar"
)

// DemoNights is the number of nights the demo runs end-to-end (Req 10.3).
const DemoNights = 7

// DefaultBaseSeed is the base seed the demo uses when a caller supplies none.
const DefaultBaseSeed int64 = 1

// seedStride spreads consecutive nights apart in the seed space so night N and
// night N+1 run visibly different worlds while staying a pure function of the
// base seed. It is prime to avoid accidental alignment with any map/loop period.
const seedStride int64 = 10_007

// gateMatches is K for the demo gate: one match per opponent. The demo crew is
// deterministic given its tactics, so extra seeds would only repeat the result
// and slow the run.
const gateMatches = 1

// ErrStopped is returned by Run when a live season is stopped between nights
// (Live.Stop reported true).
var ErrStopped = errors.New("season: stopped")

// Config configures a season run.
type Config struct {
	// Nights is how many nights to run. When <= 0 it defaults to 1.
	Nights int
	// BaseSeed anchors every per-night seed (see NightSeed). When 0 the runner
	// uses DefaultBaseSeed.
	BaseSeed int64
	// TurnLimit overrides the GM turn limit for every night when positive.
	TurnLimit int
	// Tuned applies the demo's turn-limit schedule (see tunedTurnLimit).
	Tuned bool
	// Live, when set, runs the season for a watching audience: it wires a
	// referee into each night's GM and calls the hooks for pacing and display.
	// Headless runs leave it nil, so novel moves get the absent-referee default
	// (Req 7.6) and nothing ever waits on a human.
	Live *Live
}

// Live carries the hooks `serve` uses to watch a season as it happens. Every
// hook runs on the season goroutine. Wall-clock pacing belongs in the hooks,
// never in the engine.
type Live struct {
	// Referee is consulted by the GM on a novel Red move.
	Referee gm.Referee
	// NightOffset is added to the night number recorded in the ledger, so a
	// server that loops seasons over one ledger keeps every night distinct.
	// Displayed night numbers stay 1..N.
	NightOffset int
	// OnNightStart is called at dusk with the night's freshly built World.
	OnNightStart func(n int, theme string, w *arena.World)
	// OnTurn is called at the start of every turn of a real night.
	OnTurn func(n int, theme string, turn int, w *arena.World)
	// OnNightEnd is called after the morning loop with the night's result.
	OnNightEnd func(nr NightResult, w *arena.World)
	// Stop is checked before each night; returning true ends the season with
	// ErrStopped.
	Stop func() bool
}

func (c Config) withDefaults() Config {
	if c.Nights <= 0 {
		c.Nights = 1
	}
	if c.BaseSeed == 0 {
		c.BaseSeed = DefaultBaseSeed
	}
	return c
}

// NightSeed derives the deterministic per-night seed for night n (1-based) from
// a base seed: a pure arithmetic function of (base, n), no wall clock.
func NightSeed(base int64, n int) int64 {
	return base + int64(n)*seedStride
}

// NightResult is the outcome of one night within a season, plus the morning
// that followed it.
type NightResult struct {
	// Night is the 1-based night number within the season.
	Night int
	// Theme is the night's theme name.
	Theme string
	// Seed is the per-night seed (NightSeed(base, Night)).
	Seed int64
	// Winner is the side that won the night.
	Winner gm.Winner
	// VaultBreached reports whether the night ended on a Red exfiltration.
	VaultBreached bool
	// Turns is how many turns were played before the night ended.
	Turns int
	// Score is the damage-prevented score on a Blue win (zero on a Red win).
	Score int
	// StateHash is the night's final Arena state hash (hex).
	StateHash string
	// RedVersion and BlueVersion are the playbook versions that played tonight.
	RedVersion, BlueVersion int
	// Wards are the rooms Blue warded at dusk tonight.
	Wards []arena.NodeID
	// Whistles counts the novel moves the GM escalated tonight; NovelRejected
	// counts those ruled illegal (by a human or the absent-referee default).
	Whistles, NovelRejected int
	// Promoted names the playbooks promoted the following morning, e.g.
	// "blue v2".
	Promoted []string
	// RedElo and BlueElo are each team's current champion rating after the
	// morning (see the package note on what the curves mean).
	RedElo, BlueElo float64
	// Unlocks is the cumulative set of classes unlocked through this night.
	Unlocks []string
}

// Result is the whole season's outcome.
type Result struct {
	Nights            []NightResult
	RedWins, BlueWins int
	// FinalRedElo and FinalBlueElo are the champions' ratings after the last
	// morning.
	FinalRedElo, FinalBlueElo float64
	// LedgerPath is where the ledger was written ("(in-memory)" for memory).
	LedgerPath string
	// Elapsed is the wall-clock duration of the run (measurement only).
	Elapsed time.Duration
}

// Runner executes a season against a ledger and an Elo store. Build one with
// New. Each season should get a fresh Elo store (versions restart at v1).
type Runner struct {
	store      *ledger.Store
	elo        *evolve.EloStore
	themes     *night.Catalog
	provider   llm.Provider
	ledgerPath string
}

// New builds a season Runner. All four stores/providers must be non-nil.
func New(store *ledger.Store, elo *evolve.EloStore, themes *night.Catalog, provider llm.Provider, ledgerPath string) (*Runner, error) {
	if store == nil {
		return nil, fmt.Errorf("season: nil ledger store")
	}
	if elo == nil {
		return nil, fmt.Errorf("season: nil elo store")
	}
	if themes == nil {
		return nil, fmt.Errorf("season: nil night catalog")
	}
	if provider == nil {
		return nil, fmt.Errorf("season: nil provider")
	}
	return &Runner{store: store, elo: elo, themes: themes, provider: provider, ledgerPath: ledgerPath}, nil
}

// lineage is one team's playbook history within a season: every version's
// tactics (index v-1), the current champion and the promoted hall of fame.
type lineage struct {
	team     arena.Team
	versions []Tactics
	current  int
	promoted []int // ascending; includes v1
}

func newLineage(team arena.Team) *lineage {
	return &lineage{team: team, versions: []Tactics{{}}, current: 1, promoted: []int{1}}
}

func (l *lineage) tactics() Tactics { return l.versions[l.current-1] }

func (l *lineage) tv(v int) evolve.TeamVersion { return evolve.TeamVersion{Team: l.team, Version: v} }

// seasonState is the per-Run mutable state.
type seasonState struct {
	cfg        Config
	red, blue  *lineage
	memory     *crewMemory
	improvised bool
	scratch    *ledger.Store
	memo       map[string]gm.Result
}

// Run executes the configured number of nights in sequence and returns the
// season Result. A headless run is a pure function of cfg save for Elapsed.
func (r *Runner) Run(cfg Config) (Result, error) {
	cfg = cfg.withDefaults()
	start := time.Now()

	scratch, err := ledger.OpenMemory()
	if err != nil {
		return Result{}, fmt.Errorf("season: open gate ledger: %w", err)
	}
	defer func() { _ = scratch.Close() }()

	st := &seasonState{
		cfg:     cfg,
		red:     newLineage(arena.TeamRed),
		blue:    newLineage(arena.TeamBlue),
		memory:  newCrewMemory(),
		scratch: scratch,
		memo:    map[string]gm.Result{},
	}

	res := Result{LedgerPath: r.ledgerPath, FinalRedElo: evolve.StartRating, FinalBlueElo: evolve.StartRating}
	for n := 1; n <= cfg.Nights; n++ {
		if cfg.Live != nil && cfg.Live.Stop != nil && cfg.Live.Stop() {
			return res, ErrStopped
		}
		nr, err := r.runNight(st, n)
		if err != nil {
			return Result{}, fmt.Errorf("season: night %d: %w", n, err)
		}
		res.Nights = append(res.Nights, nr)
		switch nr.Winner {
		case gm.WinnerRed:
			res.RedWins++
		case gm.WinnerBlue:
			res.BlueWins++
		}
		res.FinalRedElo = nr.RedElo
		res.FinalBlueElo = nr.BlueElo
	}
	res.Elapsed = time.Since(start)
	return res, nil
}

// ledgerNight is the night number recorded in the ledger for season night n.
func (st *seasonState) ledgerNight(n int) int {
	if st.cfg.Live != nil {
		return st.cfg.Live.NightOffset + n
	}
	return n
}

// runNight plays one real night, then its morning.
func (r *Runner) runNight(st *seasonState, n int) (NightResult, error) {
	seed := NightSeed(st.cfg.BaseSeed, n)
	themeName := "Unthemed Night"
	if theme, ok := r.themes.Theme(n); ok {
		themeName = theme.Name
	}
	unlocks := r.themes.CumulativeUnlocks(n)
	ln := st.ledgerNight(n)

	reg, auth := sar.NewRegistry()
	if err := crew.RegisterAll(reg); err != nil {
		return NightResult{}, fmt.Errorf("register crew: %w", err)
	}
	wards := st.blue.tactics().Wards
	world, err := buildWorld(seed, wards)
	if err != nil {
		return NightResult{}, fmt.Errorf("build world: %w", err)
	}

	gcfg := gm.Config{
		Seed:            seed,
		Theme:           themeName,
		UnlockedClasses: unlocks,
		TurnLimit:       r.turnLimit(st.cfg, n),
	}
	policy := newDemoPolicy(seed, st.red.tactics(), unlocks, st.memory)
	policy.improvise = true
	policy.used = &st.improvised
	if live := st.cfg.Live; live != nil {
		gcfg.Referee = live.Referee
		if live.OnTurn != nil {
			policy.onTurn = func(turn int) { live.OnTurn(n, themeName, turn, world) }
		}
		if live.OnNightStart != nil {
			live.OnNightStart(n, themeName, world)
		}
	}

	g, err := gm.New(world, reg, auth, r.store, ln, gcfg)
	if err != nil {
		return NightResult{}, fmt.Errorf("new gm: %w", err)
	}
	redVersion, blueVersion := st.red.current, st.blue.current
	gres, err := g.RunNight(policy)
	if err != nil {
		return NightResult{}, fmt.Errorf("run night: %w", err)
	}

	// Red remembers every ward it was turned away from (a set; order-free).
	for room := range policy.bumped {
		st.memory.warded[room] = true
	}

	events, err := r.store.All()
	if err != nil {
		return NightResult{}, fmt.Errorf("read ledger: %w", err)
	}
	whistles, rejected := countWhistles(events, ln)

	promoted, redElo, blueElo, err := r.morning(st, n, events)
	if err != nil {
		return NightResult{}, err
	}

	nr := NightResult{
		Night:         n,
		Theme:         themeName,
		Seed:          seed,
		Winner:        gres.Winner,
		VaultBreached: gres.VaultBreached,
		Turns:         gres.Turns,
		Score:         gres.Score,
		StateHash:     gres.StateHash,
		RedVersion:    redVersion,
		BlueVersion:   blueVersion,
		Wards:         wards,
		Whistles:      whistles,
		NovelRejected: rejected,
		Promoted:      promoted,
		RedElo:        redElo,
		BlueElo:       blueElo,
		Unlocks:       unlocks,
	}
	if live := st.cfg.Live; live != nil && live.OnNightEnd != nil {
		live.OnNightEnd(nr, world)
	}
	return nr, nil
}

// countWhistles counts the night's whistles and the novel moves ruled illegal.
func countWhistles(events []ledger.Event, night int) (whistles, rejected int) {
	for _, e := range events {
		if e.Night != night {
			continue
		}
		switch e.Kind {
		case ledger.KindWhistle:
			whistles++
		case ledger.KindRejected:
			var b struct {
				Reason string `json:"reason"`
			}
			if decodeBody(e.Body, &b) == nil && b.Reason == "novel-move" {
				rejected++
			}
		}
	}
	return whistles, rejected
}

// turnLimit picks the turn limit for night n.
func (r *Runner) turnLimit(cfg Config, n int) int {
	if cfg.TurnLimit > 0 {
		return cfg.TurnLimit
	}
	if cfg.Tuned {
		return tunedTurnLimit(n)
	}
	return 0 // GM default.
}

// morning runs the morning loop after season night n and returns the promoted
// playbooks and both champions' ratings.
//
//  1. Debrief both teams and let each coach propose a rewritten playbook body
//     (Req 6.1, 6.2). The prose candidate is held in memory: the repo's
//     playbooks/<team>/v1.md are immutable and a demo must not litter files.
//  2. Derive each team's next tactics from the autopsy (learnBlue, learnRed).
//  3. If a team's tactics changed, gate the new version against the current
//     champion and the hall of fame (Req 6.3). Elo is recorded after every gate
//     match (Req 6.5) and a promotion is appended to the ledger.
func (r *Runner) morning(st *seasonState, n int, events []ledger.Event) (promoted []string, redElo, blueElo float64, err error) {
	ln := st.ledgerNight(n)
	if err := r.debriefAndPropose(ln, n); err != nil {
		return nil, 0, 0, err
	}

	tomorrow := r.themes.CumulativeUnlocks(n + 1)

	// Blue first, so Red's candidate is tested against tomorrow's Blue.
	if cand := learnBlue(events, ln, st.blue.tactics()); !cand.equal(st.blue.tactics()) {
		ok, err := r.gate(st, st.blue, cand, n, tomorrow)
		if err != nil {
			return nil, 0, 0, err
		}
		if ok {
			promoted = append(promoted, fmt.Sprintf("blue v%d", st.blue.current))
		}
	}
	if cand := learnRed(st.memory, tomorrow); !cand.equal(st.red.tactics()) {
		ok, err := r.gate(st, st.red, cand, n, tomorrow)
		if err != nil {
			return nil, 0, 0, err
		}
		if ok {
			promoted = append(promoted, fmt.Sprintf("red v%d", st.red.current))
		}
	}

	redElo, err = r.elo.Rating(st.red.tv(st.red.current))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("red rating: %w", err)
	}
	blueElo, err = r.elo.Rating(st.blue.tv(st.blue.current))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("blue rating: %w", err)
	}
	return promoted, redElo, blueElo, nil
}

// gate registers cand as the team's next version and runs evolve.Gate against
// the current champion and the hall of fame. It returns whether it was promoted.
func (r *Runner) gate(st *seasonState, l *lineage, cand Tactics, n int, tomorrow []string) (bool, error) {
	l.versions = append(l.versions, cand)
	version := len(l.versions)

	var hof []evolve.TeamVersion
	for _, v := range l.promoted {
		if v != l.current {
			hof = append(hof, l.tv(v))
		}
	}
	res, err := evolve.Gate(l.tv(version), l.tv(l.current), r.elo, r.store, st.matchRunner, evolve.GateConfig{
		Matches:         gateMatches,
		HallOfFame:      hof,
		BaseSeed:        NightSeed(st.cfg.BaseSeed, n+1),
		UnlockedClasses: tomorrow,
		Theme:           "Gate Trial",
	})
	if err != nil {
		return false, fmt.Errorf("gate %s v%d: %w", l.team, version, err)
	}
	if res.Promoted {
		l.current = version
		l.promoted = append(l.promoted, version)
	}
	return res.Promoted, nil
}

// matchRunner is the season's evolve.MatchRunner: one fast gate night with the
// gated side playing the given version's tactics and the other side playing its
// current champion. Gate nights record to a scratch ledger, never improvise and
// never consult a referee. Results are memoised: a gate night is a pure
// function of its inputs.
func (st *seasonState) matchRunner(side arena.Team, version int, seed int64, cfg evolve.GateConfig) (gm.Result, error) {
	red, blue := st.red.tactics(), st.blue.tactics()
	switch side {
	case arena.TeamRed:
		red = st.red.versions[version-1]
	case arena.TeamBlue:
		blue = st.blue.versions[version-1]
	}

	key := red.key() + "#" + blue.key() + "#" + strconv.FormatInt(seed, 10) + "#" +
		strconv.Itoa(cfg.TurnLimit) + "#" + joinStrings(cfg.UnlockedClasses) + "#" + joinNodes(sortedSet(st.memory.warded))
	if res, ok := st.memo[key]; ok {
		return res, nil
	}

	reg, auth := sar.NewRegistry()
	if err := crew.RegisterAll(reg); err != nil {
		return gm.Result{}, err
	}
	world, err := buildWorld(seed, blue.Wards)
	if err != nil {
		return gm.Result{}, err
	}
	g, err := gm.New(world, reg, auth, st.scratch, 1, gm.Config{
		Seed:            seed,
		Theme:           cfg.Theme,
		UnlockedClasses: cfg.UnlockedClasses,
		TurnLimit:       cfg.TurnLimit,
	})
	if err != nil {
		return gm.Result{}, err
	}
	res, err := g.RunNight(newDemoPolicy(seed, red, cfg.UnlockedClasses, st.memory))
	if err != nil {
		return gm.Result{}, err
	}
	st.memo[key] = res
	return res, nil
}

func joinStrings(xs []string) string {
	s := append([]string(nil), xs...)
	sort.Strings(s)
	out := ""
	for _, x := range s {
		out += x + ","
	}
	return out
}

func joinNodes(xs []arena.NodeID) string {
	out := ""
	for _, x := range xs {
		out += string(x) + ","
	}
	return out
}

// debriefAndPropose runs the real debrief for the ledger night and asks each
// team's coach to propose a candidate body from it (Req 6.1, 6.2), held in
// memory. seasonNight seeds the coach so a looped season repeats its prose.
func (r *Runner) debriefAndPropose(ledgerNight, seasonNight int) error {
	db, err := evolve.Debrief(r.store, ledgerNight, teamOf)
	if err != nil {
		return fmt.Errorf("debrief: %w", err)
	}

	coach := evolve.NewCoach(r.provider, NightSeed(0, seasonNight))
	ctx := context.Background()
	for _, team := range db.Teams() {
		current := startingPlaybook(team)
		if _, err := coach.Propose(ctx, team, current, db.For(team), seasonNight); err != nil {
			if !errors.Is(err, llm.ErrTimeout) {
				return fmt.Errorf("coach propose %s: %w", team, err)
			}
		}
	}
	return nil
}

// startingPlaybook returns an in-memory v1 playbook stand-in for a team so the
// coach has a parent to rewrite from.
func startingPlaybook(team arena.Team) crew.Playbook {
	return crew.Playbook{
		Team:         string(team),
		Version:      crew.PlaybookVersion,
		Parent:       "none",
		CreatedNight: 0,
		Body:         fmt.Sprintf("Starting %s strategy: hold the line and learn from the night.", team),
	}
}

// teamOf is the agent→team resolver the debrief uses.
func teamOf(id arena.AgentID) (arena.Team, bool) {
	for _, m := range crew.All() {
		if m.ID == id {
			return m.Team, true
		}
	}
	return arena.TeamNeutral, false
}

// tunedTurnLimit is the demo turn-limit schedule: short nights keep the
// seven-night demo fast headless and watchable live. Night 1's massacre ends
// on its own (the vault falls by turn 6); a held night runs to the limit.
func tunedTurnLimit(n int) int {
	_ = n
	return 16
}
