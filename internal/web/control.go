package web

// control.go — small parsing helpers shared by the referee control routes
// (task 13.2). Kept out of live.go so the HTTP flow there reads cleanly.

import (
	"strconv"

	"ward-and-wraith/internal/arena"
)

// teamFromString maps a form/query team value to an arena.Team. Anything other
// than "red" or "blue" falls back to neutral, so a malformed veto param never
// panics — it just records against a neutral-team promotion.
func teamFromString(s string) arena.Team {
	switch s {
	case "red":
		return arena.TeamRed
	case "blue":
		return arena.TeamBlue
	default:
		return arena.TeamNeutral
	}
}

// atoiDefault parses s as a base-10 int, returning def when s is empty or not a
// number. Veto version params are optional; a missing one defaults harmlessly.
func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}
