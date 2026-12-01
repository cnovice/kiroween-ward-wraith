package main

import (
	"path/filepath"
	"testing"
)

func TestRunDispatch(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"no args prints usage and fails", nil, 2},
		{"help", []string{"help"}, 0},
		// serve -check validates the full wiring (season + referee + Elo + web
		// server) and returns without binding a socket, so the dispatch test
		// never blocks on a live listener.
		{"serve wiring check", []string{"serve", "-check"}, 0},
		// run-nights -n runs a real (in-memory) general season and prints the
		// summary; a 2-night run exits 0.
		{"run-nights general", []string{"run-nights", "-n", "2"}, 0},
		// run-nights --demo runs the full 7-night demo to an in-memory ledger.
		{"run-nights demo", []string{"run-nights", "--demo", "-ledger", ""}, 0},
		{"replay requires ledger", []string{"replay"}, 2},
		// Replaying a ledger with no recorded night fails (exit 1): an empty or
		// nightless ledger has no NightStarted event to rebuild the World from.
		{"replay empty ledger fails", []string{"replay", "-ledger", filepath.Join(t.TempDir(), "x.db")}, 1},
		{"mcp stub", []string{"mcp"}, 0},
		{"unknown command", []string{"bogus"}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(tc.args); got != tc.want {
				t.Errorf("run(%v) = %d, want %d", tc.args, got, tc.want)
			}
		})
	}
}
