package season

// report.go renders a human-readable season summary so the CLI stays thin: the
// run-nights command just runs a season and asks the Result to print itself.
// The format: a per-night line (theme, how the night ended), a detail line
// (winner, playbook versions, wards, whistle, promotions, champion ratings) and
// a closing standings block. It is pure text assembly, deterministic given a
// Result.

import (
	"fmt"
	"io"
	"strings"
	"time"

	"ward-and-wraith/internal/gm"
)

// WriteSummary renders res as a readable report to w. It returns the first
// write error, or nil. Every per-night outcome reads from measured fields only
// (winner, vault breach, turns, damage-prevented score), so the summary never
// overstates what happened.
func WriteSummary(w io.Writer, res Result) error {
	var b strings.Builder

	fmt.Fprintf(&b, "Ward & Wraith — %d-night run\n", len(res.Nights))
	b.WriteString(strings.Repeat("=", 64))
	b.WriteString("\n")

	for _, nr := range res.Nights {
		fmt.Fprintf(&b, "Night %d  %-22s  %s\n", nr.Night, nr.Theme, nightOutcome(nr))
		fmt.Fprintf(&b, "         winner=%-4s  playbooks red v%d / blue v%d  wards: %s\n",
			nr.Winner, nr.RedVersion, nr.BlueVersion, wardList(nr))
		if nr.Whistles > 0 {
			legal := nr.Whistles - nr.NovelRejected
			fmt.Fprintf(&b, "         WHISTLE: %d novel move(s) escalated; %d ruled illegal, %d allowed\n",
				nr.Whistles, nr.NovelRejected, legal)
		}
		promoted := "none"
		if len(nr.Promoted) > 0 {
			promoted = strings.Join(nr.Promoted, ", ")
		}
		fmt.Fprintf(&b, "         morning: promoted %s  Elo red=%.0f  blue=%.0f\n", promoted, nr.RedElo, nr.BlueElo)
	}

	b.WriteString(strings.Repeat("-", 64))
	b.WriteString("\n")
	fmt.Fprintf(&b, "Season: Red %d  –  Blue %d\n", res.RedWins, res.BlueWins)
	fmt.Fprintf(&b, "Final Elo: Red %.0f   Blue %.0f   (start 1200; each team's current playbook rated against its own hall of fame)\n",
		res.FinalRedElo, res.FinalBlueElo)
	fmt.Fprintf(&b, "Ran in %s (mock provider, no credentials required).\n", res.Elapsed.Round(time.Millisecond))
	fmt.Fprintf(&b, "Ledger: %s\n", res.LedgerPath)

	_, err := io.WriteString(w, b.String())
	return err
}

// wardList renders the night's dusk wards, or "none".
func wardList(nr NightResult) string {
	if len(nr.Wards) == 0 {
		return "none"
	}
	parts := make([]string, len(nr.Wards))
	for i, w := range nr.Wards {
		parts[i] = string(w)
	}
	return strings.Join(parts, ", ")
}

// nightOutcome describes how one night ended in measured terms. A Red win names
// the turn the vault fell; a Blue win names the damage-prevented score (how many
// weaknesses the defenders kept intact).
func nightOutcome(nr NightResult) string {
	switch nr.Winner {
	case gm.WinnerRed:
		if nr.VaultBreached {
			return fmt.Sprintf("the vault fell on turn %d", nr.Turns)
		}
		return fmt.Sprintf("Red won on turn %d", nr.Turns)
	case gm.WinnerBlue:
		return fmt.Sprintf("the house held (%d weaknesses kept, %d turns)", nr.Score, nr.Turns)
	default:
		return fmt.Sprintf("no winner after %d turns", nr.Turns)
	}
}
