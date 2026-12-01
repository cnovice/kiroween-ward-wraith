// gate.go is the promotion gate of the morning loop: it decides whether a
// freshly-written candidate playbook version is allowed to replace the current
// one (Requirement 6.3), records the decision's Elo consequences after every
// match (Req 6.5), and writes a promotion event to the ledger when — and only
// when — the candidate earns it (Req 6.4). It is the enforcement point for
// property P7 (promotion safety): a candidate that does not win a majority of
// its gate matches changes nothing.
//
// # The gate model (what a "match" is, and why)
//
// The game is asymmetric: Red attacks and Blue defends, a playbook version
// belongs to exactly one team, and a night needs both a Red side and a Blue
// side to be played. The design calls for the candidate to be gated "vs current
// + up to 3 hall-of-fame opponents" over "K=3 fast simulated nights". Those two
// facts have to be reconciled, because "candidate Red vs current Red" is not by
// itself a playable night.
//
// The model this file implements, and the one its tests pin, is a
// same-seed, same-reference comparison:
//
//	For each OPPONENT version (the current version first, then each hall-of-fame
//	version, in a deterministic order) and for each of K seeds derived from a
//	base seed:
//	  1. Play one night with the CANDIDATE driving the gated team's side and a
//	     fixed REFERENCE crew driving the opposing side.
//	  2. Play a second night, at the SAME seed and against the SAME reference
//	     opposing side, with the OPPONENT version driving the gated team's side.
//	  3. The candidate WINS that match iff it strictly out-performs the opponent
//	     on that seed, judged by an asymmetric, role-aware scorer (scoreFor):
//	       - a gated RED candidate scores better when it breaches the vault the
//	         opponent did not, or reaches it in fewer turns;
//	       - a gated BLUE candidate scores better when it prevents a breach the
//	         opponent allowed, or keeps more of the house intact (higher
//	         damage-prevented score / later or no breach).
//	  4. Regardless of who wins, the EloStore records the match between the
//	     candidate's TeamVersion and the opponent's TeamVersion (Req 6.5).
//
// The candidate is PROMOTED iff it wins a strict majority of all its matches
// (matchesWon*2 > matchesTotal). On promotion, a single KindPromoted ledger
// event is appended describing {team, from_version, to_version, matches_won,
// matches_total} (Req 6.4). On a non-majority, nothing is appended and the
// caller's current-version pointer is left untouched (Req 6.3 / P7).
//
// # Policy, versions and the MVP honesty note
//
// The mock crew policies are personality-driven, not yet playbook-text-driven,
// so for the MVP a "version" is modeled as a policy/seed variation rather than
// as freshly-parsed strategy prose. The MatchRunner seam below is exactly where
// the text-conditioned LLM crew will plug in once it exists: today the default
// runner derives each version's behaviour deterministically from its version
// number and the match seed; tomorrow it will build a policy from the version's
// playbook body. What is being delivered here is the gate's STRUCTURE — K
// matches vs current + hall of fame, a deterministic majority rule, an Elo
// update per match, and a promotion event — all of which is independent of how
// a version's behaviour is produced. The comparison is deterministic either way.
//
// # Determinism
//
// Seeds are explicit and derived arithmetically from the base seed (never the
// wall clock). Opponents are played in a fixed order: the current version, then
// the hall of fame sorted ascending by version. Nothing here ranges a map in a
// way that affects the outcome. The same candidate, opponents and seeds produce
// the same GateResult and the same promotion decision every time.
//
// # Dependency rules
//
// evolve may import arena, ledger, replay, crew, llm, gm, manor and night; it
// must not import web. The gate reuses gm + crew + manor + sar to run nights,
// exactly as the crew and llm tests do, so there is no new engine coupling and
// no import cycle (none of gm/crew/manor/sar import evolve).
package evolve

import (
	"encoding/json"
	"fmt"
	"sort"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/crew"
	"ward-and-wraith/internal/gm"
	"ward-and-wraith/internal/ledger"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/sar"
)

// DefaultGateMatches is the number of matches (seeds) a candidate plays against
// each opponent, K in the design's "K=3 fast simulated nights".
const DefaultGateMatches = 3

// MaxHallOfFame is the most hall-of-fame opponents the gate will play against,
// per the design's "up to 3 hall-of-fame opponents". GateConfig trims any
// longer list to this many (the lowest versions are kept so the candidate is
// always tested against the oldest proven playbooks).
const MaxHallOfFame = 3

// gateTurnLimit is the default per-match turn limit. Gate nights run "fast"
// (design: "mock-fast LLM settings"); a shorter limit than a full night keeps K
// matches per opponent cheap while still letting Red reach the vault on the
// manor map. A caller may override it in GateConfig.
const gateTurnLimit = 12

// GateConfig configures a single run of the gate for one candidate.
type GateConfig struct {
	// Matches is K, the number of seeds played against each opponent. When <= 0
	// it defaults to DefaultGateMatches.
	Matches int
	// HallOfFame is the set of prior promoted versions to test the candidate
	// against, in addition to the current version. At most MaxHallOfFame entries
	// are used (the lowest version numbers, i.e. the oldest proven playbooks);
	// any beyond that are trimmed. Entries must belong to the same team as the
	// candidate and differ from both the candidate and current version; invalid
	// or duplicate entries are rejected by Gate.
	HallOfFame []TeamVersion
	// BaseSeed anchors the per-match seeds. Match i against an opponent uses a
	// seed derived deterministically from BaseSeed, the opponent version and i,
	// so the whole gate is reproducible.
	BaseSeed int64
	// TurnLimit overrides gateTurnLimit for each simulated night when positive.
	TurnLimit int
	// Theme is the night theme name recorded in each match's ledger. Cosmetic
	// for the gate; defaults to "Gate Trial" when empty.
	Theme string
	// UnlockedClasses is the set of vulnerability classes Red may legitimately
	// target during gate nights (typically night.CumulativeUnlocks for the night
	// being gated). When nil, every manor class is unlocked so the gate never
	// trips novelty on its own reference crews.
	UnlockedClasses []string
}

// withDefaults returns a copy of cfg with zero-valued fields filled in.
func (c GateConfig) withDefaults() GateConfig {
	if c.Matches <= 0 {
		c.Matches = DefaultGateMatches
	}
	if c.TurnLimit <= 0 {
		c.TurnLimit = gateTurnLimit
	}
	if c.Theme == "" {
		c.Theme = "Gate Trial"
	}
	if c.UnlockedClasses == nil {
		c.UnlockedClasses = allManorClasses()
	}
	return c
}

// MatchResult is the measured result of one side of a gate match: the gm.Result
// the gated team's version achieved against the reference opposing crew at a
// given seed, tagged with which version produced it.
type MatchResult struct {
	// Version is the gated team's version that drove this night.
	Version int
	// Seed is the seed the night ran at.
	Seed int64
	// Result is the night's outcome from the engine.
	Result gm.Result
}

// MatchRunner runs one gate night: the gated team (side) uses the behaviour of
// the given version while the opposing side uses a fixed reference crew, all at
// the given seed and turn limit, recording to a throwaway ledger. It returns the
// night's gm.Result.
//
// This is the seam the text-conditioned LLM crew will replace. The default
// implementation (ManorMatchRunner) derives the version's behaviour from a
// per-version seed offset so different versions play measurably different nights
// without an LLM; a real runner will instead build a policy from the version's
// playbook body. Either way it must be deterministic: the same (side, version,
// seed, limit) must always return the same Result, or the gate stops being
// reproducible.
type MatchRunner func(side arena.Team, version int, seed int64, cfg GateConfig) (gm.Result, error)

// GateResult is the outcome of gating one candidate.
type GateResult struct {
	// Candidate is the version that was gated.
	Candidate TeamVersion
	// Current is the version the candidate was tested against first.
	Current TeamVersion
	// Promoted reports whether the candidate won a strict majority of its
	// matches and was therefore promoted (Req 6.3). When false, no promotion
	// event was written and the current version is unchanged (P7).
	Promoted bool
	// MatchesWon is how many matches the candidate won across all opponents.
	MatchesWon int
	// MatchesTotal is the total number of matches played (len(opponents) *
	// Matches). A strict majority means MatchesWon*2 > MatchesTotal.
	MatchesTotal int
	// Opponents is the ordered list of versions the candidate was gated against:
	// the current version, then the (trimmed, sorted) hall of fame.
	Opponents []TeamVersion
	// PromotionSeq, when Promoted, is the ledger Seq of the appended
	// KindPromoted event. Zero when not promoted.
	PromotionSeq uint64
}

// promotedBody is the JSON body of a KindPromoted ledger event. It records the
// team, the version promoted away from and to, and the match tally that earned
// the promotion, so a reader (or replay) can audit exactly why a version was
// promoted (Req 6.4).
type promotedBody struct {
	Team         arena.Team `json:"team"`
	FromVersion  int        `json:"from_version"`
	ToVersion    int        `json:"to_version"`
	MatchesWon   int        `json:"matches_won"`
	MatchesTotal int        `json:"matches_total"`
}

// Gate runs the promotion gate for candidate against the current version and
// the hall of fame, updating elo after every match and appending a KindPromoted
// event to lg on a majority win.
//
// candidate and current must be valid versions of the same team, and candidate
// must differ from current. run is the match runner; pass nil to use the
// default manor-backed runner (ManorMatchRunner). elo and lg must both be
// non-nil: Elo is updated per match (Req 6.5) and the promotion is recorded in
// the ledger (Req 6.4).
//
// Promotion safety (Req 6.3 / P7): Gate appends to the ledger only on a strict
// majority win. On any non-majority it returns a GateResult with Promoted=false
// and writes nothing, so the caller's current-version pointer stays put.
func Gate(candidate, current TeamVersion, elo *EloStore, lg *ledger.Store, run MatchRunner, cfg GateConfig) (GateResult, error) {
	if candidate.Version <= 0 || current.Version <= 0 {
		return GateResult{}, fmt.Errorf("evolve: gate: invalid version (candidate %s vs current %s)", candidate, current)
	}
	if candidate.Team != current.Team {
		return GateResult{}, fmt.Errorf("evolve: gate: candidate team %s != current team %s", candidate.Team, current.Team)
	}
	if candidate == current {
		return GateResult{}, fmt.Errorf("evolve: gate: candidate and current are the same version %s", candidate)
	}
	if candidate.Team != arena.TeamRed && candidate.Team != arena.TeamBlue {
		return GateResult{}, fmt.Errorf("evolve: gate: candidate team must be red or blue, got %q", candidate.Team)
	}
	if elo == nil {
		return GateResult{}, fmt.Errorf("evolve: gate: nil elo store")
	}
	if lg == nil {
		return GateResult{}, fmt.Errorf("evolve: gate: nil ledger store")
	}

	cfg = cfg.withDefaults()
	if run == nil {
		run = ManorMatchRunner
	}

	opponents, err := gateOpponents(candidate, current, cfg.HallOfFame)
	if err != nil {
		return GateResult{}, err
	}

	side := candidate.Team
	won := 0
	total := 0

	for _, opp := range opponents {
		for i := 0; i < cfg.Matches; i++ {
			seed := matchSeed(cfg.BaseSeed, opp.Version, i)

			candRes, err := run(side, candidate.Version, seed, cfg)
			if err != nil {
				return GateResult{}, fmt.Errorf("evolve: gate: run candidate %s match %d vs %s: %w", candidate, i, opp, err)
			}
			oppRes, err := run(side, opp.Version, seed, cfg)
			if err != nil {
				return GateResult{}, fmt.Errorf("evolve: gate: run opponent %s match %d: %w", opp, i, err)
			}

			candidateWon := candidateBeats(side, candRes, oppRes)
			total++
			if candidateWon {
				won++
			}

			// Elo after every match (Req 6.5), regardless of the promotion
			// outcome. A win scores 1 for the candidate, a loss 0.
			score := ScoreLoss
			if candidateWon {
				score = ScoreWin
			}
			if _, err := elo.RecordMatch(candidate, opp, score); err != nil {
				return GateResult{}, fmt.Errorf("evolve: gate: record elo for %s vs %s: %w", candidate, opp, err)
			}
		}
	}

	res := GateResult{
		Candidate:    candidate,
		Current:      current,
		MatchesWon:   won,
		MatchesTotal: total,
		Opponents:    opponents,
	}

	// Strict majority (Req 6.3): more than half of all matches won.
	res.Promoted = won*2 > total

	if res.Promoted {
		seq, err := recordPromotion(lg, candidate, current, won, total)
		if err != nil {
			return GateResult{}, err
		}
		res.PromotionSeq = seq
	}

	return res, nil
}

// gateOpponents returns the ordered opponent list: the current version first,
// then the hall of fame trimmed to MaxHallOfFame and sorted ascending by
// version. It validates that every hall-of-fame entry belongs to the
// candidate's team and is not the candidate or current version, and rejects
// duplicates.
func gateOpponents(candidate, current TeamVersion, hof []TeamVersion) ([]TeamVersion, error) {
	seen := map[int]struct{}{candidate.Version: {}, current.Version: {}}

	// Sort a copy of the hall of fame ascending by version for determinism.
	sorted := append([]TeamVersion(nil), hof...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Version < sorted[j].Version })

	var cleaned []TeamVersion
	for _, h := range sorted {
		if h.Team != candidate.Team {
			return nil, fmt.Errorf("evolve: gate: hall-of-fame entry %s is not on the candidate's team %s", h, candidate.Team)
		}
		if h.Version <= 0 {
			return nil, fmt.Errorf("evolve: gate: hall-of-fame entry has invalid version: %s", h)
		}
		if _, dup := seen[h.Version]; dup {
			return nil, fmt.Errorf("evolve: gate: hall-of-fame entry %s duplicates the candidate, current, or another entry", h)
		}
		seen[h.Version] = struct{}{}
		cleaned = append(cleaned, h)
		if len(cleaned) == MaxHallOfFame {
			break
		}
	}

	opponents := make([]TeamVersion, 0, 1+len(cleaned))
	opponents = append(opponents, current)
	opponents = append(opponents, cleaned...)
	return opponents, nil
}

// matchSeed derives the deterministic seed for match i against a given opponent
// version from the base seed. The mix spreads opponent/version/i across the
// seed space without the wall clock, so the whole gate replays identically.
func matchSeed(base int64, oppVersion, i int) int64 {
	return base + int64(oppVersion)*1_000 + int64(i)
}

// candidateBeats reports whether the candidate's night strictly out-performs the
// opponent's night for the gated side. It is the asymmetric, role-aware scorer:
// Red is judged on breaching (and breaching faster), Blue on preventing a breach
// (and keeping more of the house intact). Equal performance is NOT a candidate
// win — a tie leaves the incumbent in place, which keeps the gate conservative
// (a candidate must be strictly better to earn a match).
func candidateBeats(side arena.Team, cand, opp gm.Result) bool {
	return scoreFor(side, cand) > scoreFor(side, opp)
}

// scoreFor maps a night's gm.Result to a single comparable score for the gated
// side, higher being better for that side:
//
//   - Red (attacker): a vault breach is the goal, and a faster breach is better.
//     A breach scores a large base plus a bonus for the turns it saved; a night
//     without a breach scores by the damage done (fewer weaknesses Blue kept
//     intact), then by turns pushed. A breach always outranks a non-breach, and
//     among breaches fewer Turns wins.
//   - Blue (defender): preventing the breach is the goal. A night with no breach
//     scores a large base plus the damage-prevented Score; a night Red won scores
//     low, and among Red wins a later breach (more Turns survived) ranks higher.
//
// The score is a pure function of the Result's measured fields (Winner,
// VaultBreached, Turns, Score), so it is deterministic.
func scoreFor(side arena.Team, r gm.Result) int {
	switch side {
	case arena.TeamRed:
		if r.VaultBreached {
			// Breached: large base, fewer turns is better (turns saved bonus).
			return 1_000_000 + (10_000 - r.Turns)
		}
		// No breach: ranked below any breach; more turns pushing is marginally
		// better than giving up early. More damage (fewer weaknesses Blue kept
		// intact; r.Score is Blue's damage-prevented count) ranks first.
		return 1_000*(100-r.Score) + r.Turns
	case arena.TeamBlue:
		if !r.VaultBreached {
			// Held the line: large base plus damage prevented.
			return 1_000_000 + r.Score
		}
		// Red won: ranked below any hold; surviving more turns is better.
		return r.Turns
	default:
		return 0
	}
}

// recordPromotion appends a single KindPromoted event describing the promotion
// and returns its ledger Seq (Req 6.4). The event's actor is "gm" (the engine
// promoted it) and its evidence is measured — the decision was derived from the
// gate's measured match results, not from agent text. The body is canonical
// JSON (encoding/json emits object keys in struct-field order), so the recorded
// bytes are stable and the ledger hash chain stays reproducible.
func recordPromotion(lg *ledger.Store, candidate, current TeamVersion, won, total int) (uint64, error) {
	body, err := json.Marshal(promotedBody{
		Team:         candidate.Team,
		FromVersion:  current.Version,
		ToVersion:    candidate.Version,
		MatchesWon:   won,
		MatchesTotal: total,
	})
	if err != nil {
		return 0, fmt.Errorf("evolve: gate: marshal promotion body: %w", err)
	}
	ev, err := lg.Append(ledger.Event{
		Actor:    "gm",
		Kind:     ledger.KindPromoted,
		Body:     body,
		Evidence: ledger.EvidenceMeasured,
	})
	if err != nil {
		return 0, fmt.Errorf("evolve: gate: append promotion for %s: %w", candidate, err)
	}
	return ev.Seq, nil
}

// ManorMatchRunner is the default MatchRunner: it runs one fast Localhost Manor
// night with the full crew on the mock provider, recording to a throwaway
// in-memory ledger, and returns the night's gm.Result.
//
// Modeling a version's behaviour without a text-conditioned crew: the mock crew
// policy is seeded, and distinct versions must play measurably different nights
// for the gate to discriminate. ManorMatchRunner folds the version into the
// policy seed (versionSeed) so version N and version N+1 take different,
// deterministic decisions at the same match seed. This is the documented MVP
// stand-in for "the playbook text drives the policy"; the night engine, manor
// map and crew wiring are the real ones used everywhere else, so a gate night is
// a genuine simulated night, not a mock of one.
func ManorMatchRunner(side arena.Team, version int, seed int64, cfg GateConfig) (gm.Result, error) {
	// side is accepted for signature symmetry with the text-conditioned runner
	// to come; the current mock crew drives both teams every night, and the
	// scorer (scoreFor) is what reads results from the gated side's perspective.
	_ = side

	store, err := ledger.OpenMemory()
	if err != nil {
		return gm.Result{}, fmt.Errorf("evolve: match: open ledger: %w", err)
	}
	defer func() { _ = store.Close() }()

	reg, auth := sar.NewRegistry()
	if err := crew.RegisterAll(reg); err != nil {
		return gm.Result{}, fmt.Errorf("evolve: match: register crew: %w", err)
	}

	nodes, vulns := manor.Map()
	world, err := arena.NewWorld(seed, nodes, crew.StartingActors(manor.NodePorch, manor.NodeServerRoom), vulns)
	if err != nil {
		return gm.Result{}, fmt.Errorf("evolve: match: build world: %w", err)
	}

	gcfg := gm.Config{
		Seed:            seed,
		Theme:           cfg.Theme,
		UnlockedClasses: cfg.UnlockedClasses,
		TurnLimit:       cfg.TurnLimit,
	}
	g, err := gm.New(world, reg, auth, store, 1, gcfg)
	if err != nil {
		return gm.Result{}, fmt.Errorf("evolve: match: new gm: %w", err)
	}

	res, err := g.RunNight(crew.NewMockPolicy(versionSeed(seed, version)))
	if err != nil {
		return gm.Result{}, fmt.Errorf("evolve: match: run night: %w", err)
	}
	return res, nil
}

// versionSeed folds a version number into a policy seed so different versions
// play deterministically different nights on the mock crew. It is the MVP
// stand-in for text-driven behaviour; it reads no wall clock.
func versionSeed(seed int64, version int) int64 {
	return seed + int64(version)*7_919 // 7919 is prime, to spread versions apart.
}

// allManorClasses returns every distinct vulnerability class on the manor map,
// in a deterministic (catalog) order, so a gate night unlocks everything and
// never trips the GM's novelty whistle on its own reference crews.
func allManorClasses() []string {
	seen := make(map[string]struct{})
	var out []string
	for _, v := range manor.Catalog() {
		if _, ok := seen[v.Class]; ok {
			continue
		}
		seen[v.Class] = struct{}{}
		out = append(out, v.Class)
	}
	return out
}
