package web

import (
	"ward-and-wraith/internal/arena"
	"ward-and-wraith/internal/manor"
)

// SampleState builds a believable mid-night Localhost Manor snapshot for the
// static manor view this task ships. Task 13.2 replaces this with live GM state
// pushed over SSE; until then the page needs a plausible world to paint so the
// floor plan shows all four Requirement 8.1 states at once: rooms Blue has lit
// with its flashlight, rooms still under fog, rooms Red has breached, and a
// visible Red wraith deep in the house.
//
// It builds the real manor world (so the layout, vault and vulnerability siting
// are exactly the engine's), then drives it through a short scripted sequence
// using only legal arena moves — the same mechanics a real night uses. Nothing
// here is random: the sequence is fixed, so the demo manor renders identically
// every time.
func SampleState() arena.Snapshot {
	w, err := manor.NewWorld(1337)
	if err != nil {
		// NewWorld only fails on a malformed map, which is a programming error
		// in the static manor data, not runtime input. A broken static map
		// means a broken build.
		panic("web: sample world: " + err.Error())
	}

	// Blue hunter starts in the server room; walk it around the first floor and
	// down the spine, lighting rooms with its flashlight (a Blue look/move
	// reveals a node). Each move is adjacent and legal per the manor edge list.
	blueTour := []arena.Move{
		{Actor: manor.AgentBlueHunter, Type: arena.MoveLook},
		{Actor: manor.AgentBlueHunter, Type: arena.MoveMove, Target: manor.NodeOffice},
		{Actor: manor.AgentBlueHunter, Type: arena.MoveMove, Target: manor.NodeServerRoom},
		{Actor: manor.AgentBlueHunter, Type: arena.MoveMove, Target: manor.NodeMeetingRoom},
		// Set a trap in the meeting room so the spectator view shows a ward.
		{Actor: manor.AgentBlueHunter, Type: arena.MoveAct, Kind: arena.ActTrap},
		{Actor: manor.AgentBlueHunter, Type: arena.MoveMove, Target: manor.NodeServerRoom},
		{Actor: manor.AgentBlueHunter, Type: arena.MoveMove, Target: manor.NodeOffice},
	}

	// Red wraith enters from the porch and pushes inward toward the cellar,
	// breaching the annex (an exploitable legacy-service weakness) on the way.
	// Red ends on the archive — one storey up, deep enough to read as a threat.
	redRaid := []arena.Move{
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeLobby},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeAnnex},
		// Breach the annex's abandoned-legacy-service weakness.
		{Actor: manor.AgentRedWraith, Type: arena.MoveAct, Kind: arena.ActBreach},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeLobby},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeServerRoom},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeOffice},
		{Actor: manor.AgentRedWraith, Type: arena.MoveMove, Target: manor.NodeArchive},
	}

	// Apply moves; ignore per-move outcomes — an occasional rejection (e.g. a
	// trap on an already-trapped node) is harmless for a static demo and the
	// Arena never mutates on a rejected move.
	for _, mv := range blueTour {
		_, _ = w.Apply(mv)
	}
	for _, mv := range redRaid {
		_, _ = w.Apply(mv)
	}

	return w.Snapshot()
}

// SampleMeta returns the header context that pairs with SampleState: a mid-run
// night with a themed name, matching the demo's "Night 3" framing.
func SampleMeta() RenderMeta {
	return RenderMeta{Night: 3, Turn: 7, Theme: "The Whispering Mirror"}
}
