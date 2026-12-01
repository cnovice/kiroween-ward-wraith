package sar

import (
	"encoding/json"
	"errors"
	"testing"

	"ward-and-wraith/internal/arena"
)

// completeManifest returns a fully-populated, valid manifest for an agent id.
func completeManifest(id arena.AgentID) Manifest {
	return Manifest{
		ID:       id,
		Team:     arena.TeamRed,
		Role:     RoleScout,
		Persona:  "a whispering shade that drifts the corridors",
		Allowed:  []arena.MoveType{arena.MoveLook, arena.MoveMove},
		Budget:   Budget{Tokens: 1000, Moves: 20},
		Playbook: PlaybookRef{Team: arena.TeamRed, Version: 1},
	}
}

// --- Req 2.1: registration requires a complete manifest ---

func TestRegister_AcceptsCompleteManifest(t *testing.T) {
	r, _ := NewRegistry()
	if err := r.Register(completeManifest("red-scout")); err != nil {
		t.Fatalf("expected complete manifest to register, got %v", err)
	}
	if r.Len() != 1 {
		t.Fatalf("expected 1 registered agent, got %d", r.Len())
	}
	st, ok := r.State("red-scout")
	if !ok || st != Registered {
		t.Fatalf("new agent should start Registered, got state=%v ok=%v", st, ok)
	}
}

func TestRegister_RejectsMissingField(t *testing.T) {
	cases := []struct {
		name  string
		mutat func(m *Manifest)
	}{
		{"missing id", func(m *Manifest) { m.ID = "" }},
		{"invalid team", func(m *Manifest) { m.Team = arena.Team("ghost") }},
		{"invalid role", func(m *Manifest) { m.Role = Role("goblin") }},
		{"missing persona", func(m *Manifest) { m.Persona = "" }},
		{"nil allowed", func(m *Manifest) { m.Allowed = nil }},
		{"empty allowed", func(m *Manifest) { m.Allowed = []arena.MoveType{} }},
		{"unknown move", func(m *Manifest) { m.Allowed = []arena.MoveType{"teleport"} }},
		{"negative token budget", func(m *Manifest) { m.Budget.Tokens = -1 }},
		{"negative move budget", func(m *Manifest) { m.Budget.Moves = -1 }},
		{"zero playbook version", func(m *Manifest) { m.Playbook.Version = 0 }},
		{"invalid playbook team", func(m *Manifest) { m.Playbook.Team = arena.Team("") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := NewRegistry()
			m := completeManifest("agent")
			tc.mutat(&m)
			err := r.Register(m)
			if !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("expected ErrInvalidManifest, got %v", err)
			}
			if r.Len() != 0 {
				t.Fatalf("rejected manifest must not be stored; Len=%d", r.Len())
			}
		})
	}
}

func TestRegister_RejectsDuplicate(t *testing.T) {
	r, _ := NewRegistry()
	if err := r.Register(completeManifest("dup")); err != nil {
		t.Fatalf("first register failed: %v", err)
	}
	err := r.Register(completeManifest("dup"))
	if !errors.Is(err, ErrDuplicateAgent) {
		t.Fatalf("expected ErrDuplicateAgent, got %v", err)
	}
}

func TestRegister_AllRolesValid(t *testing.T) {
	roles := []Role{
		RoleScout, RoleBreacher, RolePersister,
		RoleWatcher, RoleAnalyst, RoleResponder,
		RoleCoach, RoleNarrator, RoleCaster,
	}
	for _, role := range roles {
		r, _ := NewRegistry()
		m := completeManifest("a")
		m.Role = role
		if err := r.Register(m); err != nil {
			t.Fatalf("role %q should be valid, got %v", role, err)
		}
	}
}

func TestRegister_CopiesAllowedSlice(t *testing.T) {
	r, _ := NewRegistry()
	allowed := []arena.MoveType{arena.MoveLook, arena.MoveMove}
	m := completeManifest("iso")
	m.Allowed = allowed
	if err := r.Register(m); err != nil {
		t.Fatalf("register failed: %v", err)
	}
	// Mutating the caller's slice must not widen the stored permissions.
	allowed[0] = arena.MoveAct
	got, _ := r.Manifest("iso")
	if got.Allowed[0] != arena.MoveLook {
		t.Fatalf("stored manifest was mutated via caller slice: %v", got.Allowed)
	}
}

// --- Req 2.2: GM-only, ordered lifecycle transitions ---

func TestTransition_GMAuthorityWalksLegalOrder(t *testing.T) {
	r, gm := NewRegistry()
	if err := r.Register(completeManifest("a")); err != nil {
		t.Fatal(err)
	}
	steps := []State{Ready, Active, Suspended, Active, Suspended, Retired}
	for _, to := range steps {
		if err := gm.Transition(r, "a", to); err != nil {
			t.Fatalf("legal transition to %v failed: %v", to, err)
		}
		if st, _ := r.State("a"); st != to {
			t.Fatalf("expected state %v, got %v", to, st)
		}
	}
}

func TestTransition_RejectsIllegalOrder(t *testing.T) {
	cases := []struct {
		name string
		from State
		to   State
	}{
		{"skip ready", Registered, Active},
		{"skip to retired from registered", Registered, Retired},
		{"skip to suspended from ready", Ready, Suspended},
		{"backwards to registered", Ready, Registered},
		{"retired is terminal", Retired, Active},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, gm := NewRegistry()
			if err := r.Register(completeManifest("a")); err != nil {
				t.Fatal(err)
			}
			// Drive to the from-state via legal steps.
			if err := driveTo(gm, r, "a", tc.from); err != nil {
				t.Fatalf("setup: %v", err)
			}
			err := gm.Transition(r, "a", tc.to)
			if !errors.Is(err, ErrIllegalTransition) {
				t.Fatalf("expected ErrIllegalTransition for %v->%v, got %v", tc.from, tc.to, err)
			}
			if st, _ := r.State("a"); st != tc.from {
				t.Fatalf("rejected transition must not change state; got %v", st)
			}
		})
	}
}

func TestTransition_RejectsSameState(t *testing.T) {
	r, gm := NewRegistry()
	if err := r.Register(completeManifest("a")); err != nil {
		t.Fatal(err)
	}
	if err := gm.Transition(r, "a", Registered); !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("no-op transition should be rejected, got %v", err)
	}
}

func TestTransition_UnknownAgent(t *testing.T) {
	r, gm := NewRegistry()
	if err := gm.Transition(r, "ghost", Ready); !errors.Is(err, ErrUnknownAgent) {
		t.Fatalf("expected ErrUnknownAgent, got %v", err)
	}
}

// TestTransition_RequiresBoundAuthority demonstrates the structural GM-only
// barrier: a forged zero-value authority, a nil authority, and an authority
// minted for a different registry all fail. The ONLY authority that works is
// the one NewRegistry handed back alongside this registry.
func TestTransition_RequiresBoundAuthority(t *testing.T) {
	r, gm := NewRegistry()
	if err := r.Register(completeManifest("a")); err != nil {
		t.Fatal(err)
	}

	// Forged zero-value authority: not bound, cannot transition.
	forged := &GMAuthority{}
	if err := forged.Transition(r, "a", Ready); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("forged authority should be unauthorized, got %v", err)
	}

	// Nil authority.
	var nilAuth *GMAuthority
	if err := nilAuth.Transition(r, "a", Ready); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("nil authority should be unauthorized, got %v", err)
	}

	// Authority minted for a *different* registry cannot drive this one.
	_, otherGM := NewRegistry()
	if err := otherGM.Transition(r, "a", Ready); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("foreign authority should be unauthorized, got %v", err)
	}

	// State unchanged by any of the failed attempts.
	if st, _ := r.State("a"); st != Registered {
		t.Fatalf("unauthorized attempts must not change state; got %v", st)
	}

	// The genuine, bound authority succeeds.
	if err := gm.Transition(r, "a", Ready); err != nil {
		t.Fatalf("bound authority should succeed, got %v", err)
	}
}

// --- Req 2.3: all messaging routed through the GM; no direct channel ---

func TestRoute_DeliversToCorrectRecipient(t *testing.T) {
	r, gm := NewRegistry()
	for _, id := range []arena.AgentID{"sender", "recipient", "bystander"} {
		if err := r.Register(completeManifest(id)); err != nil {
			t.Fatal(err)
		}
	}
	payload, _ := json.Marshal(map[string]string{"intel": "window ajar"})
	env := Envelope{From: "sender", To: "recipient", Night: 1, Turn: 3, Type: EnvReport, Payload: payload, TraceID: "t-1"}
	if err := gm.Route(r, env); err != nil {
		t.Fatalf("route failed: %v", err)
	}

	// Recipient received exactly the envelope; bystander got nothing.
	got, err := gm.Inbox(r, "recipient")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].From != "sender" || got[0].TraceID != "t-1" {
		t.Fatalf("recipient inbox wrong: %+v", got)
	}
	n, err := gm.PeekInbox(r, "bystander")
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("bystander should have no mail, got %d", n)
	}

	// Draining is destructive: a second read is empty.
	again, _ := gm.Inbox(r, "recipient")
	if len(again) != 0 {
		t.Fatalf("inbox should be drained, got %d", len(again))
	}
}

func TestRoute_PreservesDeliveryOrder(t *testing.T) {
	r, gm := NewRegistry()
	for _, id := range []arena.AgentID{"s", "d"} {
		if err := r.Register(completeManifest(id)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		env := Envelope{From: "s", To: "d", Turn: i, Type: EnvMove}
		if err := gm.Route(r, env); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := gm.Inbox(r, "d")
	if len(got) != 5 {
		t.Fatalf("expected 5 envelopes, got %d", len(got))
	}
	for i, e := range got {
		if e.Turn != i {
			t.Fatalf("delivery order broken at %d: turn=%d", i, e.Turn)
		}
	}
}

func TestRoute_RejectsBadEnvelopes(t *testing.T) {
	r, gm := NewRegistry()
	for _, id := range []arena.AgentID{"s", "d"} {
		if err := r.Register(completeManifest(id)); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name string
		env  Envelope
	}{
		{"unknown type", Envelope{From: "s", To: "d", Type: EnvType("gossip")}},
		{"unknown sender", Envelope{From: "ghost", To: "d", Type: EnvMove}},
		{"unknown recipient", Envelope{From: "s", To: "ghost", Type: EnvMove}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := gm.Route(r, tc.env); !errors.Is(err, ErrUndeliverable) {
				t.Fatalf("expected ErrUndeliverable, got %v", err)
			}
		})
	}
}

// TestRoute_RequiresBoundAuthority shows the routing path is GM-only too: there
// is no exported way to deliver an envelope without the bound authority, which
// is how "no direct agent-to-agent channel" is enforced — the sole send path
// goes through the GM.
func TestRoute_RequiresBoundAuthority(t *testing.T) {
	r, gm := NewRegistry()
	for _, id := range []arena.AgentID{"s", "d"} {
		if err := r.Register(completeManifest(id)); err != nil {
			t.Fatal(err)
		}
	}
	env := Envelope{From: "s", To: "d", Type: EnvMove}

	forged := &GMAuthority{}
	if err := forged.Route(r, env); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("forged authority must not route, got %v", err)
	}
	_, otherGM := NewRegistry()
	if err := otherGM.Route(r, env); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("foreign authority must not route, got %v", err)
	}

	// Nothing was delivered to d through either failed attempt.
	if n, _ := gm.PeekInbox(r, "d"); n != 0 {
		t.Fatalf("unauthorized routes must not deliver; inbox has %d", n)
	}
}

func TestInbox_UnauthorizedAndUnknown(t *testing.T) {
	r, gm := NewRegistry()
	if err := r.Register(completeManifest("a")); err != nil {
		t.Fatal(err)
	}
	forged := &GMAuthority{}
	if _, err := forged.Inbox(r, "a"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("forged authority must not read inbox, got %v", err)
	}
	if _, err := gm.Inbox(r, "ghost"); !errors.Is(err, ErrUnknownAgent) {
		t.Fatalf("expected ErrUnknownAgent, got %v", err)
	}
}

// --- Budget helpers ---

func TestBudget_Spend(t *testing.T) {
	b := Budget{Tokens: 100, Moves: 5}
	if !b.CanSpend(10, 1) {
		t.Fatal("should afford 10 tokens / 1 move")
	}
	nb, ok := b.Spend(10, 1)
	if !ok || nb.Tokens != 90 || nb.Moves != 4 {
		t.Fatalf("spend wrong: %+v ok=%v", nb, ok)
	}
	// Overspend returns original unchanged.
	if _, ok := b.Spend(1000, 0); ok {
		t.Fatal("overspend should not be affordable")
	}
	if b.Tokens != 100 || b.Moves != 5 {
		t.Fatalf("original budget mutated: %+v", b)
	}
}

// --- Determinism ---

func TestAgentIDs_SortedDeterministic(t *testing.T) {
	// Register in a shuffled order; AgentIDs must always come back sorted.
	ids := []arena.AgentID{"zeta", "alpha", "mu", "beta", "omega"}
	r, _ := NewRegistry()
	for _, id := range ids {
		if err := r.Register(completeManifest(id)); err != nil {
			t.Fatal(err)
		}
	}
	want := []arena.AgentID{"alpha", "beta", "mu", "omega", "zeta"}
	for iter := 0; iter < 50; iter++ {
		got := r.AgentIDs()
		if len(got) != len(want) {
			t.Fatalf("len mismatch: %v", got)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("AgentIDs not sorted/deterministic: %v", got)
			}
		}
	}
}

func TestState_String(t *testing.T) {
	cases := map[State]string{
		Registered: "Registered",
		Ready:      "Ready",
		Active:     "Active",
		Suspended:  "Suspended",
		Retired:    "Retired",
		State(99):  "State(99)",
	}
	for s, want := range cases {
		if got := s.String(); got != want {
			t.Fatalf("State(%d).String() = %q, want %q", int(s), got, want)
		}
	}
}

// driveTo walks an agent from Registered to the target state using only legal
// steps, so lifecycle tests can set up an arbitrary starting state.
func driveTo(gm *GMAuthority, r *Registry, id arena.AgentID, target State) error {
	path := map[State][]State{
		Registered: {},
		Ready:      {Ready},
		Active:     {Ready, Active},
		Suspended:  {Ready, Active, Suspended},
		Retired:    {Ready, Active, Retired},
	}
	for _, step := range path[target] {
		if err := gm.Transition(r, id, step); err != nil {
			return err
		}
	}
	return nil
}
