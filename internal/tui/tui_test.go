package tui

import (
	"testing"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

func newModel() *Model {
	cfg := config.Default()
	m := &Model{cfg: cfg, keys: bindings(cfg.Keys), width: 120, height: 30, input: textinput.New()}
	m.input.Prompt = "> "
	m.envs = []*env{{Env: Env{Name: "box"}}}
	m.envs[0].state = proto.State{
		Workspaces: []model.Workspace{{ID: "main", Name: "main", Kind: "main"}, {ID: "ws1", Name: "norns-dev", Kind: "managed", State: "ready"}},
		Agents: []proto.AgentView{
			{Agent: model.Agent{ID: "a1", WorkspaceID: "main", Name: "claude", Lifecycle: model.LifecycleLive}, Workspace: "main", Activity: model.ActivityWorking},
			{Agent: model.Agent{ID: "a2", WorkspaceID: "main", Name: "egdir", Lifecycle: model.LifecycleLive}, Workspace: "main", Activity: model.ActivityIdle},
			{Agent: model.Agent{ID: "a3", WorkspaceID: "ws1", Name: "norns", Lifecycle: model.LifecycleLive}, Workspace: "norns-dev", Activity: model.ActivityWaiting, Attention: model.AttentionWaiting},
		},
	}
	m.rebuild()
	m.selectID("a1")
	return m
}

func press(m *Model, k string) {
	msg := tea.KeyPressMsg{Text: k}
	if len(k) == 1 {
		msg.Code = rune(k[0])
	} else {
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "f":
			msg = tea.KeyPressMsg{Code: 'f', Text: "f"}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "ctrl+p":
			msg = tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}
		}
	}
	m.Update(msg)
}

func TestKeysDispatchToActions(t *testing.T) {
	m := newModel()
	if m.selected() == nil || m.selected().Name != "claude" {
		t.Fatalf("initial selection %+v", m.selected())
	}
	press(m, "j")
	if m.selected().Name != "egdir" {
		t.Fatalf("j moved to %s", m.selected().Name)
	}
	press(m, "j") // lands on the norns-dev workspace header, which is selectable
	if m.selected() != nil || m.rows[m.cursor].wsID != "ws1" {
		t.Fatalf("j should land on the workspace header, got row %+v", m.rows[m.cursor])
	}
	press(m, "z") // fold it: its agent disappears from the list
	for _, r := range m.rows {
		if r.agent != nil && r.agent.ID == "a3" && r.env != nil && !m.folded["box/ws1"] {
			t.Fatal("folded workspace still lists its agent")
		}
	}
	press(m, "z") // unfold
	press(m, "j")
	if m.selected() == nil || m.selected().Name != "norns" {
		t.Fatalf("j after unfolding should reach norns, got %+v", m.selected())
	}
	press(m, "k")
	press(m, "k")
	press(m, "k")
	press(m, "n") // next attention wraps to norns
	if m.selected().Name != "norns" {
		t.Fatalf("n moved to %s", m.selected().Name)
	}
	press(m, "g")
	press(m, "g") // chord: the top row is the environment header
	if m.cursor != 0 || !m.rows[0].envHeader {
		t.Fatalf("g g should land on the first row, got %d", m.cursor)
	}
}

func TestModesAndPalette(t *testing.T) {
	m := newModel()
	press(m, ":")
	if m.mode != modePalette || len(m.palette) != len(m.actions()) {
		t.Fatalf("palette: mode %v items %d", m.mode, len(m.palette))
	}
	for _, r := range "interr" {
		press(m, string(r))
	}
	if len(m.palette) == 0 || m.palette[0].ID != "agent.interrupt" {
		t.Fatalf("palette ranking: %+v", m.palette)
	}
	press(m, "esc")
	if m.mode != modeNav {
		t.Fatal("esc did not close the palette")
	}
	press(m, "?")
	if m.mode != modeHelp {
		t.Fatal("help did not open")
	}
	press(m, "esc")
	press(m, "/")
	for _, r := range "norns" {
		press(m, string(r))
	}
	if len(m.rows) != 3 || !m.rows[0].envHeader || m.rows[2].agent == nil || m.rows[2].agent.Name != "norns" {
		t.Fatalf("filter rows: %+v", m.rows)
	}
	press(m, "esc")
	if m.filter != "" || len(m.rows) < 5 {
		t.Fatalf("esc should clear the filter: %q %d", m.filter, len(m.rows))
	}
}

func TestUnavailableActionExplains(t *testing.T) {
	m := newModel()
	m.envs[0].state.Agents[0].Lifecycle = model.LifecycleGone
	m.showGone = true
	m.rebuild()
	m.selectID("a1")
	press(m, "x") // interrupt a gone agent
	if m.flash == "" || !contains(m.flash, "gone") {
		t.Fatalf("flash %q", m.flash)
	}
}

func TestSelectionSurvivesEvents(t *testing.T) {
	m := newModel()
	press(m, "j") // egdir
	ev := proto.Event{Seq: 9, Type: "agent.changed", Agent: &proto.AgentView{Agent: model.Agent{ID: "a0", WorkspaceID: "main", Name: "aaa", Lifecycle: model.LifecycleLive}, Workspace: "main", Activity: model.ActivityWorking}}
	m.applyEvent(m.envs[0], ev)
	if m.selected().ID != "a2" {
		t.Fatalf("selection jumped to %s", m.selected().Name)
	}
	m.applyEvent(m.envs[0], proto.Event{Seq: 10, Type: "agent.changed", Agent: &proto.AgentView{Agent: model.Agent{ID: "a2", WorkspaceID: "main", Name: "egdir", Lifecycle: model.LifecycleLive}, Workspace: "main", Activity: model.ActivityWaiting, Attention: model.AttentionWaiting}})
	if m.selected().Activity != model.ActivityWaiting || m.envs[0].state.Seq != 10 {
		t.Fatalf("event not applied in place: %+v seq %d", m.selected(), m.envs[0].state.Seq)
	}
	m.applyEvent(m.envs[0], proto.Event{Seq: 11, Type: "agent.removed", Agent: &proto.AgentView{Agent: model.Agent{ID: "a2"}}})
	if a := m.selected(); a != nil && a.ID == "a2" {
		t.Fatal("removed agent still selected")
	}
	_ = time.Now
}

func TestViewRendersEveryMode(t *testing.T) {
	m := newModel()
	for _, k := range []string{"", "?", "esc", ":", "esc", "/", "esc", "m"} {
		if k != "" {
			press(m, k)
		}
		if v := m.View(); v.Content == "" {
			t.Fatalf("empty view after %q", k)
		}
	}
}

func contains(s, sub string) bool { return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0) }
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestInteractModeKeysGoToTheAgentAndLeaveKeyReturns(t *testing.T) {
	m := newModel()
	var sent []proto.KeysParams
	m.send = func(_ *env, p proto.KeysParams) error { sent = append(sent, p); return nil }
	press(m, "i")
	if m.mode != modeInteract {
		t.Fatalf("i should enter interact mode, got %v", m.mode)
	}
	// Navigation keys are not actions here; they belong to the agent, in order.
	before := m.selected().ID
	press(m, "j")
	press(m, "enter")
	if m.selected().ID != before {
		t.Fatal("j moved the selection while interacting")
	}
	if len(sent) != 2 || sent[0].Agent != before || sent[0].Text != "j" || sent[1].Keys[0] != "Enter" {
		t.Fatalf("keys sent: %+v", sent)
	}
	// Clicking another row switches where keys go.
	m.click(tea.Mouse{X: 2, Y: 4, Button: tea.MouseLeft}) // row 3: egdir, below the env header and the main header
	press(m, "x")
	if last := sent[len(sent)-1]; last.Agent == before || last.Text != "x" {
		t.Fatalf("after clicking another row keys still went to %s: %+v", before, last)
	}
	m.Update(tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl})
	if m.mode != modeNav {
		t.Fatalf("ctrl+] should return to the list, got %v", m.mode)
	}
	if v := m.View(); v.Content == "" {
		t.Fatal("empty view")
	}
}

func TestInteractNeedsLiveAgent(t *testing.T) {
	m := newModel()
	m.envs[0].state.Agents[0].Lifecycle = model.LifecycleGone
	m.showGone = true
	m.rebuild()
	m.selectID("a1")
	press(m, "i")
	if m.mode == modeInteract || !contains(m.flash, "gone") {
		t.Fatalf("interact on an exited agent: mode %v flash %q", m.mode, m.flash)
	}
}

func TestFirstLoadSelectsWhoNeedsYouElseALiveAgent(t *testing.T) {
	m := newModel()
	m.selectedID, m.rows = "", nil // as on first load
	m.rebuild()
	if m.selected().Name != "norns" {
		t.Fatalf("first load should land on the waiting agent, got %s", m.selected().Name)
	}
	m2 := newModel()
	m2.selectedID, m2.rows = "", nil
	m2.envs[0].state.Agents[2].Attention = model.AttentionNone
	m2.envs[0].state.Agents[0].Lifecycle = model.LifecycleGone
	m2.rebuild()
	if m2.selected().Name != "egdir" {
		t.Fatalf("with nobody waiting, first live agent: got %s", m2.selected().Name)
	}
}

func TestDeltaFramesPatchTheScreen(t *testing.T) {
	m := newModel()
	m.applyFrame(proto.ScreenResult{Agent: "a1", Lines: []string{"one", "two", "three"}, CursorY: 1})
	m.applyFrame(proto.ScreenResult{Agent: "a1", Delta: map[int]string{1: "TWO"}, Rows: 3, CursorY: 2})
	if got := m.screen.Lines; len(got) != 3 || got[1] != "TWO" || got[0] != "one" || m.screen.CursorY != 2 {
		t.Fatalf("delta not applied: %v", got)
	}
	if !m.applyFrame(proto.ScreenResult{Agent: "a1", Delta: map[int]string{0: "x"}, Rows: 5}) || m.screen.Lines[0] != "one" {
		t.Fatal("a delta with no base must be refused and ask for a full frame")
	}
}

func TestServersAndTunnelsAreRowsAndGoneIsHidden(t *testing.T) {
	m := newModel()
	m.envs[0].state.Extras = map[string]proto.Extras{"ws1": {
		Services: []proto.Service{{Port: 4000, Proc: "python3", PID: 35, HostPort: 32778}},
		Tunnels:  []proto.Tunnel{{PID: 9, Command: "ssh -N -L 4000:localhost:32778 box", Ports: []int{4000, 32778}}},
	}}
	m.envs[0].state.Agents[1].Lifecycle = model.LifecycleGone
	m.rebuild()
	var servers, tunnels, notes int
	for _, r := range m.rows {
		if r.item != nil && r.item.kind == "server" {
			servers++
		}
		if r.item != nil && r.item.kind == "tunnel" {
			tunnels++
		}
		if r.note != "" {
			notes++
		}
		if r.agent != nil && r.agent.ID == "a2" {
			t.Fatal("a gone window must be hidden by default")
		}
	}
	if servers != 1 || tunnels != 1 || notes != 1 {
		t.Fatalf("servers %d tunnels %d notes %d", servers, tunnels, notes)
	}
	press(m, ".")
	found := false
	for _, r := range m.rows {
		if r.agent != nil && r.agent.ID == "a2" {
			found = true
		}
	}
	if !found {
		t.Fatal(". should show gone windows")
	}
	// A server row is selectable and has its own detail view.
	for i, r := range m.rows {
		if r.item != nil && r.item.kind == "server" {
			m.cursor = i
			m.afterMove()
		}
	}
	if m.selected() != nil || m.selectedItem() == nil || !contains(m.viewDetail(80, 10), "server on :4000") {
		t.Fatal("server item detail")
	}
}

func TestNextAttentionUnfoldsAndFindsTheRealRow(t *testing.T) {
	m := newModel()
	m.folded = map[string]bool{"box/ws1": true} // norns-dev folded; norns needs attention
	m.rebuild()
	press(m, "n")
	if a := m.selected(); a == nil || a.Name != "norns" {
		t.Fatalf("n should land on norns, got %+v", a)
	}
	if m.folded["box/ws1"] {
		t.Fatal("n should have unfolded the workspace")
	}
	seen := 0
	for _, r := range m.rows {
		if r.agent != nil && r.agent.ID == "a3" {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("an agent must appear exactly once, saw %d", seen)
	}
	press(m, "n") // one agent needs attention: n stays on it rather than cycling to nothing
	if a := m.selected(); a == nil || a.Name != "norns" {
		t.Fatalf("second n: %+v", a)
	}
}

func TestRebuildKeepsTheCursorOnAHeader(t *testing.T) {
	m := newModel()
	press(m, "g")
	press(m, "g") // the environment header
	if !m.rows[m.cursor].envHeader {
		t.Fatal("expected the env header")
	}
	// A background update must not move the cursor off the header.
	m.applyEvent(m.envs[0], proto.Event{Seq: 12, Type: "agent.changed", Agent: &proto.AgentView{Agent: model.Agent{ID: "a9", WorkspaceID: "main", Name: "zzz", Lifecycle: model.LifecycleLive}, Workspace: "main", Activity: model.ActivityWaiting, Attention: model.AttentionWaiting}})
	if !m.rows[m.cursor].envHeader {
		t.Fatalf("cursor jumped to row %d: %+v", m.cursor, m.rows[m.cursor])
	}
}

func TestBoardPanels(t *testing.T) {
	cases := map[string]proto.AgentView{
		"agents":  {Agent: model.Agent{Profile: "claude", Lifecycle: model.LifecycleLive}},
		"shells":  {Agent: model.Agent{Lifecycle: model.LifecycleShell}},
		"servers": {Agent: model.Agent{Lifecycle: model.LifecycleLive}, Serving: []int{4000}},
	}
	for want, a := range cases {
		if got := boardPanel(&a); got != want {
			t.Errorf("%v: %q, want %q", a.Agent, got, want)
		}
	}
	tool := proto.AgentView{Agent: model.Agent{Lifecycle: model.LifecycleLive, Command: "nvim"}}
	if boardPanel(&tool) != "shells" {
		t.Fatal("a tool sits with the shells")
	}
	m := newModel()
	e := &env{Env: Env{Name: "local"}}
	e.state.Agents = []proto.AgentView{
		{Agent: model.Agent{ID: "a", Name: "zed", WorkspaceID: "main", Profile: "claude", Lifecycle: model.LifecycleLive}},
		{Agent: model.Agent{ID: "b", Name: "ant", WorkspaceID: "main", Profile: "claude", Lifecycle: model.LifecycleLive}, Attention: model.AttentionWaiting},
		{Agent: model.Agent{ID: "s", Name: "sh", WorkspaceID: "main", Lifecycle: model.LifecycleShell}},
	}
	ps := m.boardPanels(e, "main")
	if len(ps) != 2 || ps[0].name != "agents" || ps[0].sel.ID != "b" || ps[1].name != "shells" {
		t.Fatalf("panels %+v", ps)
	}
	m.boardTab = map[string]string{"main/agents": "a"}
	if ps := m.boardPanels(e, "main"); ps[0].sel.ID != "a" {
		t.Fatal("the chosen tab wins")
	}
}

func TestRowsSayNothingWithoutEvidence(t *testing.T) {
	m := newModel()
	a := &proto.AgentView{Agent: model.Agent{ID: "x", Name: "claude", Command: "2.1.314", Profile: "claude", Lifecycle: model.LifecycleLive,
		Observation: model.Observation{Activity: model.ActivityUnknown, Source: model.SourceTmux, At: time.Now()}}, Activity: model.ActivityUnknown, Inferred: true}
	row := ansi.Strip(m.renderAgent(a, 40, false))
	if contains(row, "unknown") || contains(row, "2.1.314") || contains(row, "0s") {
		t.Fatalf("row should be quiet: %q", row)
	}
	a.Name, a.Profile = "2.1.314", "claude"
	if row := ansi.Strip(m.renderAgent(a, 40, false)); !contains(row, "claude") {
		t.Fatalf("a window named after the version should show the agent: %q", row)
	}
	sh := &proto.AgentView{Agent: model.Agent{ID: "s", Name: "shell", Command: "bash", Lifecycle: model.LifecycleShell}, Activity: model.ActivityUnknown}
	if row := ansi.Strip(m.renderAgent(sh, 40, false)); contains(row, "shell  ") && contains(row, "unknown") {
		t.Fatalf("shell row: %q", row)
	}
}
