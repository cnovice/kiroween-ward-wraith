// Command wraith is the single static binary for Ward & Wraith.
//
// It dispatches to one of four subcommands:
//
//	serve        run the web UI + live night streaming
//	run-nights   run one or more nights headless
//	replay       replay a recorded ledger and verify the final state
//	mcp          expose the Arena as an MCP server for external agents
//
// Each subcommand is a stub for now; later tasks flesh them out. The binary
// runs fully offline on a mock LLM provider when no credentials are set.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"

	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/manor"
	"ward-and-wraith/internal/mcpserver"
	"ward-and-wraith/internal/replay"
	"ward-and-wraith/internal/season"
)

const usage = `wraith — Ward & Wraith: a self-evolving red/blue AI security wargame

Usage:
  wraith <command> [flags]

Commands:
  serve        Start the web UI and stream nights live over SSE
  run-nights   Run one or more nights headless and record the ledger
  replay       Replay a recorded ledger and verify the final Arena state
  mcp          Expose the Arena as an MCP server (look, move, probe, act, report)

Run "wraith <command> -h" for command-specific flags.
`

func main() {
	os.Exit(run(os.Args[1:]))
}

// run returns a process exit code so it can be unit tested without os.Exit.
func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}

	cmd, rest := args[0], args[1:]
	switch cmd {
	case "serve":
		return cmdServe(rest)
	case "run-nights":
		return cmdRunNights(rest)
	case "replay":
		return cmdReplay(rest)
	case "mcp":
		return cmdMCP(rest)
	case "-h", "--help", "help":
		fmt.Fprint(os.Stdout, usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "wraith: unknown command %q\n\n", cmd)
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
}

// cmdServe starts the web UI: it runs a demo season to an in-memory ledger and
// Elo store, wires a referee and the Elo chart into the web server, mounts it on
// -addr, and runs a background driver that animates the demo's final night onto
// the live manor view over SSE. Everything is offline on the mock provider (Req
// 10.1); the Arena is a pure simulation with no real ports or agent-code
// execution (Req 10.2).
//
// With -check the command validates the full wiring (season + referee + Elo +
// web server) and returns immediately without listening — used by CI and tests
// to exercise the serve path without blocking on a live socket.
func cmdServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", ":8080", "address for the web UI to listen on")
	check := fs.Bool("check", false, "validate wiring and exit without listening")
	turnDelay := fs.Duration("turn-delay", season.DefaultFrameInterval, "pause between turns in the live view")
	refTimeout := fs.Duration("referee-timeout", season.DefaultAbsentTimeout, "how long a whistle waits with no browser connected before the absent-referee default applies")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	live, err := season.ServeWith(season.ServeOptions{FrameInterval: *turnDelay, AbsentTimeout: *refTimeout})
	if err != nil {
		fmt.Fprintf(os.Stderr, "wraith serve: %v\n", err)
		return 1
	}
	defer func() { _ = live.Close() }()

	if *check {
		fmt.Printf("wraith serve: wiring OK (web UI + referee + Elo chart + commentary ready; would listen on %s)\n", *addr)
		return 0
	}

	// Run the background night driver so the manor view shows motion, and cancel
	// it on shutdown (SIGINT/SIGTERM).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go live.StartDriver(ctx)

	srv := &http.Server{Addr: *addr, Handler: live.Handler}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()

	fmt.Printf("wraith serve: Localhost Manor live at http://%s (mock provider, offline). Idle until you press Start Demo in the page (plays Nights 1-7 once, then waits again); rule the whistle in the page. Ctrl-C to stop.\n", *addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "wraith serve: %v\n", err)
		return 1
	}
	return 0
}

// cmdRunNights runs one or more nights headless and prints the season summary.
//
//	wraith run-nights --demo [-ledger PATH]   the Req 10.3 demo: 7 nights,
//	                                          tuned arc, mock provider, offline.
//	wraith run-nights -n K -seed S [-ledger PATH]  a general K-night run.
//
// With no credentials the whole run is offline on the mock provider (Req 10.1);
// the Arena is a pure simulation, so nothing opens a port or runs agent output
// (Req 10.2). The ledger is written to -ledger (default ./demo-ledger.db for the
// demo, in-memory for a general run unless -ledger is given) so `wraith replay`
// can read it afterwards.
func cmdRunNights(args []string) int {
	fs := flag.NewFlagSet("run-nights", flag.ContinueOnError)
	count := fs.Int("n", 1, "number of nights to run (general mode)")
	seed := fs.Int64("seed", 1, "base RNG seed for deterministic play (general mode)")
	demo := fs.Bool("demo", false, "run the 7-night demo end-to-end (Req 10.3)")
	ledgerPath := fs.String("ledger", "", "path to write the ledger to (default ./demo-ledger.db for --demo, in-memory otherwise)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	var (
		res season.Result
		err error
	)
	if *demo {
		path := *ledgerPath
		if path == season.InMemoryLedger {
			path = "./demo-ledger.db"
		}
		res, err = season.RunDemo(path)
	} else {
		res, err = season.RunSeason(*ledgerPath, *count, *seed)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "wraith run-nights: %v\n", err)
		return 1
	}

	if err := season.WriteSummary(os.Stdout, res); err != nil {
		fmt.Fprintf(os.Stderr, "wraith run-nights: write summary: %v\n", err)
		return 1
	}
	return 0
}

// defaultWorldFactory rebuilds a night's initial World from the real Localhost
// Manor map (package manor). It receives the seed read from the ledger's
// NightStarted event; manor.NewWorld has exactly the replay.WorldFactory shape,
// so wiring it here closes the replay seam and makes `wraith replay` work
// end-to-end on a recorded ledger.
var defaultWorldFactory replay.WorldFactory = manor.NewWorld

func cmdReplay(args []string) int {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	ledgerPath := fs.String("ledger", "", "path to the ledger to replay")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *ledgerPath == "" {
		fmt.Fprintln(os.Stderr, "wraith replay: -ledger is required")
		return 2
	}

	res, err := replay.ReplayFile(*ledgerPath, defaultWorldFactory)
	switch {
	case err == nil:
		fmt.Printf("wraith replay: %s\n", *ledgerPath)
		fmt.Printf("  integrity: verified\n")
		fmt.Printf("  seed:      %d\n", res.Seed)
		fmt.Printf("  moves:     %d re-applied\n", res.MovesApplied)
		fmt.Printf("  state:     REPRODUCED (hash %s)\n", res.Recomputed)
		return 0

	case errors.Is(err, replay.ErrMismatch):
		fmt.Fprintf(os.Stderr, "wraith replay: final state NOT reproduced\n")
		fmt.Fprintf(os.Stderr, "  recomputed: %s\n", res.Recomputed)
		fmt.Fprintf(os.Stderr, "  recorded:   %s\n", res.Recorded)
		return 1

	case errors.Is(err, replay.ErrBrokenChain):
		fmt.Fprintf(os.Stderr, "wraith replay: ledger integrity check failed — replay aborted: %v\n", err)
		return 1

	default:
		fmt.Fprintf(os.Stderr, "wraith replay: %v\n", err)
		return 1
	}
}

// cmdMCP exposes the Arena as an MCP server over JSON-RPC 2.0 stdio — the
// standard MCP transport, and the mode registered in .kiro/settings/mcp.json so
// Kiro itself can drive a night during development. It publishes exactly the
// five Arena tools (look, move, probe, act, report); the tool-set closure check
// (Req 3.4) runs at startup and refuses to serve if the set ever drifts.
//
//	wraith mcp [-seed S] [-actor ID]   serve over stdio (blocks on stdin)
//	wraith mcp -check                  validate wiring and exit without serving
//
// The server builds a fresh Localhost Manor world for -seed and acts on behalf
// of -actor (default the Red wraith). It is a dev/control channel reading stdin;
// it opens no simulated-vulnerability ports (Req 10.2). The -mode flag is
// accepted for compatibility with the mcp.json registration but does not change
// behaviour.
func cmdMCP(args []string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	seed := fs.Int64("seed", 1, "per-night RNG seed for the Arena world")
	actor := fs.String("actor", string(manor.AgentRedWraith), "agent id the tool calls act as")
	mode := fs.String("mode", "", "run mode (accepted for mcp.json compatibility; no effect)")
	check := fs.Bool("check", false, "validate wiring and exit without serving over stdio")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	_ = *mode

	world, err := manor.NewWorld(*seed)
	if err != nil {
		fmt.Fprintf(os.Stderr, "wraith mcp: build world: %v\n", err)
		return 1
	}

	srv, err := mcpserver.New(mcpserver.Options{
		World: world,
		Actor: arena.AgentID(*actor),
	})
	if err != nil {
		// A non-nil error here means the tool-set closure check failed (Req
		// 3.4): the night outcome is invalid and the server must not serve.
		fmt.Fprintf(os.Stderr, "wraith mcp: %v\n", err)
		return 1
	}

	if *check {
		fmt.Printf("wraith mcp: wiring OK — exposes %v over stdio (seed %d, actor %s)\n",
			srv.ToolNames(), *seed, *actor)
		return 0
	}

	fmt.Fprintf(os.Stderr, "wraith mcp: Localhost Manor Arena on stdio (JSON-RPC 2.0). Tools: %v. EOF to stop.\n",
		srv.ToolNames())
	if err := srv.Serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "wraith mcp: %v\n", err)
		return 1
	}
	return 0
}
