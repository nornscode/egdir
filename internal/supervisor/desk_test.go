package supervisor

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/tmux"
)

// The desk on a private tmux server: eg's window is "main:eg" (a sleep
// stands in for eg), agents live in "main" and in another session "other"
// whose only window is the agent's.

func deskFixture(t *testing.T) (tmux.Server, *Service, proto.ClientInfo, string) {
	t.Helper()
	srv := testServer(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := srv.NewSession(ctx, "main", "eg", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewWindow(ctx, "main", "norns", dir, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewSession(ctx, "other", "fulla", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	_ = srv.KeepOnExit(ctx, "other:fulla")
	egWin, _ := srv.Display(ctx, "main:eg", "#{window_id}")
	egPane, _ := srv.Display(ctx, "main:eg", "#{pane_id}")
	_ = srv.SetPaneOption(ctx, egPane, optDesk, "1") // what the TUI does as it starts inside tmux
	svc, st := testService(t, srv, dir)
	t.Cleanup(func() { st.Close() })
	svc.Reconcile(ctx)
	return srv, svc, proto.ClientInfo{TTY: "/dev/pts/none", Overview: egWin, Pane: egPane}, dir
}

func agentNamed(t *testing.T, svc *Service, name string) proto.AgentView {
	t.Helper()
	a, perr := svc.Agent(name)
	if perr != nil {
		t.Fatalf("%s: %v", name, perr)
	}
	return a
}

func TestDeskPullKeepsRecordsAndSessions(t *testing.T) {
	srv, svc, client, _ := deskFixture(t)
	ctx := context.Background()
	norns, fulla := agentNamed(t, svc, "main/norns"), agentNamed(t, svc, "other/fulla")

	res, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: norns.ID}, Client: client})
	if perr != nil || !res.Pulled {
		t.Fatalf("pull norns: %v %+v", perr, res)
	}
	if res, perr = svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: fulla.ID}, Client: client, Select: true}); perr != nil || !res.Pulled {
		t.Fatalf("pull fulla: %v %+v", perr, res)
	}
	// Both panes sit in eg's window, the ids unchanged, the options set.
	panes, err := srv.WindowPanes(ctx, client.Overview)
	if err != nil || len(panes) != 3 {
		t.Fatalf("desk panes: %v %+v", err, panes)
	}
	for _, p := range panes {
		switch p.PaneID {
		case client.Pane:
			if !p.IsDesk {
				t.Fatalf("eg's pane is not marked: %+v", p)
			}
		case norns.PaneID:
			if p.Home != "main" || p.Name != "norns" {
				t.Fatalf("norns marks: %+v", p)
			}
		case fulla.PaneID:
			if p.Home != "other" || p.Name != "fulla" {
				t.Fatalf("fulla marks: %+v", p)
			}
			if roe, _ := srv.Display(ctx, p.PaneID, "#{remain-on-exit}"); roe != "on" {
				t.Fatalf("remain-on-exit lost on the way: %q", roe)
			}
		default:
			t.Fatalf("unexpected pane on the desk: %+v", p)
		}
	}
	if active, _ := srv.Display(ctx, client.Overview, "#{pane_id}"); active != fulla.PaneID {
		t.Fatalf("Select did not put the keys in fulla's pane: %s", active)
	}
	// "other" lost its only window to the desk and lives on through the hold window.
	if !srv.HasSession(ctx, "other") {
		t.Fatal("session other ended")
	}

	// Discovery keeps both agents, under their workspaces, live, on the desk.
	svc.Reconcile(ctx)
	n, f := agentNamed(t, svc, "main/norns"), agentNamed(t, svc, "other/fulla")
	if n.ID != norns.ID || f.ID != fulla.ID {
		t.Fatalf("records replaced: %s→%s %s→%s", norns.ID, n.ID, fulla.ID, f.ID)
	}
	if n.Lifecycle != model.LifecycleLive || f.Lifecycle != model.LifecycleLive {
		t.Fatalf("lifecycle on the desk: %s %s", n.Lifecycle, f.Lifecycle)
	}
	if n.Desk != client.Overview || f.Desk != client.Overview || n.WindowID != client.Overview {
		t.Fatalf("desk not recorded: %+v %+v", n, f)
	}
	state := svc.State()
	for _, a := range state.Agents {
		if a.Name == holdWindow || a.Name == "eg" {
			t.Fatalf("%s listed as an agent", a.Name)
		}
	}
	for _, w := range state.Workspaces {
		if w.Kind == "host" && !w.Running {
			t.Fatalf("workspace %s stopped by the pull", w.Name)
		}
	}

	// A hook report through the pane's window name still lands, and the border follows.
	if perr := svc.Report(ctx, proto.ReportParams{Workspace: "other", Window: "fulla", Event: "Notification", Message: "may I?", At: time.Now()}); perr != nil {
		t.Fatal(perr)
	}
	if f = agentNamed(t, svc, "other/fulla"); f.Activity != model.ActivityWaiting {
		t.Fatalf("report on a desk pane: %+v", f)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if st, _ := srv.Display(ctx, fulla.PaneID, "#{@eg_state}"); st == "waiting !" {
			break
		}
		if time.Now().After(deadline) {
			st, _ := srv.Display(ctx, fulla.PaneID, "#{@eg_state}")
			t.Fatalf("border state: %q", st)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Release fulla: back in "other" under its name, the hold window gone.
	if _, perr := svc.DeskRelease(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: fulla.ID}}); perr != nil {
		t.Fatal(perr)
	}
	svc.Reconcile(ctx)
	f = agentNamed(t, svc, "other/fulla")
	if f.Desk != "" || f.PaneID != fulla.PaneID {
		t.Fatalf("after release: %+v", f)
	}
	if name, _ := srv.Display(ctx, fulla.PaneID, "#{session_name}:#{window_name}"); name != "other:fulla" {
		t.Fatalf("released to %s", name)
	}
	if ids, _ := srv.WindowIDs(ctx, "other"); len(ids) != 1 {
		t.Fatalf("hold window still there: %v", ids)
	}
	if home, _ := srv.Display(ctx, fulla.PaneID, "#{@eg_home}"); home != "" {
		t.Fatalf("@eg_home not cleared: %q", home)
	}

	// Kill on the desk takes the pane and leaves eg's.
	if _, perr := svc.Kill(ctx, norns.ID); perr != nil {
		t.Fatal(perr)
	}
	panes, _ = srv.WindowPanes(ctx, client.Overview)
	if len(panes) != 1 || panes[0].PaneID != client.Pane {
		t.Fatalf("after kill: %+v", panes)
	}
	svc.Reconcile(ctx)
	if n = agentNamed(t, svc, "main/norns"); n.Lifecycle != model.LifecycleGone {
		t.Fatalf("killed agent: %s", n.Lifecycle)
	}
}

func TestDeskClearAndOrphanSweep(t *testing.T) {
	srv, svc, client, _ := deskFixture(t)
	ctx := context.Background()
	norns, fulla := agentNamed(t, svc, "main/norns"), agentNamed(t, svc, "other/fulla")
	for _, id := range []string{norns.ID, fulla.ID} {
		if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: id}, Client: client}); perr != nil {
			t.Fatal(perr)
		}
	}
	// Rename on the desk is the pane's name, and the window's on release.
	if _, perr := svc.Rename(ctx, proto.RenameParams{AgentRef: proto.AgentRef{Agent: norns.ID}, Name: "norns2"}); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := svc.Move(ctx, proto.MoveParams{AgentRef: proto.AgentRef{Agent: norns.ID}, Delta: 1}); perr == nil {
		t.Fatal("move on the desk should refuse")
	}
	if perr := svc.DeskClear(ctx, proto.DeskClearParams{Client: client}); perr != nil {
		t.Fatal(perr)
	}
	svc.Reconcile(ctx)
	if name, _ := srv.Display(ctx, norns.PaneID, "#{session_name}:#{window_name}"); name != "main:norns2" {
		t.Fatalf("norns released to %s", name)
	}
	if a := agentNamed(t, svc, "main/norns2"); a.ID != norns.ID || a.Desk != "" {
		t.Fatalf("after clear: %+v", a)
	}
	if name, _ := srv.Display(ctx, fulla.PaneID, "#{session_name}:#{window_name}"); name != "other:fulla" {
		t.Fatalf("fulla released to %s", name)
	}
	if panes, _ := srv.WindowPanes(ctx, client.Overview); len(panes) != 1 {
		t.Fatalf("desk after clear: %+v", panes)
	}

	// eg dies with agents on its desk: the next poll gives them back.
	if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: fulla.ID}, Client: client}); perr != nil {
		t.Fatal(perr)
	}
	if err := srv.KillPane(ctx, client.Pane); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	if name, _ := srv.Display(ctx, fulla.PaneID, "#{session_name}:#{window_name}"); name != "other:fulla" {
		t.Fatalf("orphaned pane not released: %s", name)
	}
	if a := agentNamed(t, svc, "other/fulla"); a.Desk != "" || a.Lifecycle != model.LifecycleLive {
		t.Fatalf("after the sweep: %+v", a)
	}
}

// A box's agent comes onto the desk as a pane running its ssh attach (a
// sleep stands in for the ssh), sits beside a local agent, is not taken
// for an agent of this machine, and goes when released or cleared.
func TestDeskPullsABoxAgentAsAPane(t *testing.T) {
	srv, svc, client, _ := deskFixture(t)
	ctx := context.Background()
	norns := agentNamed(t, svc, "main/norns")
	if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: norns.ID}, Client: client}); perr != nil {
		t.Fatal(perr)
	}
	remote := proto.DeskRemote{Host: "box", Agent: "ag_box1", Name: "fix-login", Session: "eg-vbox1", Argv: []string{"sleep", "300"}}
	res, perr := svc.DeskPull(ctx, proto.DeskParams{Client: client, Select: true, Remote: &remote})
	if perr != nil || !res.Pulled || res.Target != "box:fix-login" {
		t.Fatalf("pull from the box: %v %+v", perr, res)
	}
	list, perr := svc.DeskList(ctx, client)
	if perr != nil || len(list.Remote) != 1 {
		t.Fatalf("desk list: %v %+v", perr, list)
	}
	got := list.Remote[0]
	if got.Host != "box" || got.Agent != "ag_box1" || got.Session != "eg-vbox1" || got.Name != "fix-login" {
		t.Fatalf("remote pane: %+v", got)
	}
	if active, _ := srv.Display(ctx, client.Overview, "#{pane_id}"); active != got.Pane {
		t.Fatalf("Select did not put the keys in the box's pane: %s", active)
	}
	if top, _ := srv.Display(ctx, got.Pane, "#{pane_top}"); top == "0" {
		t.Fatal("the box's pane did not stack under the agent already there")
	}
	// Pulling it again keeps the one pane and hands back the spare viewer.
	again := remote
	again.Session = "eg-vbox2"
	if res, perr = svc.DeskPull(ctx, proto.DeskParams{Client: client, Remote: &again}); perr != nil || res.Pulled || res.Session != "eg-vbox2" {
		t.Fatalf("second pull: %v %+v", perr, res)
	}
	svc.Reconcile(ctx)
	for _, a := range svc.State().Agents {
		if a.PaneID == got.Pane || a.Name == "fix-login" {
			t.Fatalf("the box's pane taken for a local agent: %+v", a)
		}
	}
	// Release closes the pane and names the viewer for the box to drop.
	rel, perr := svc.DeskRelease(ctx, proto.DeskParams{Client: client, Remote: &proto.DeskRemote{Host: "box", Agent: "ag_box1"}})
	if perr != nil || rel.Session != "eg-vbox1" {
		t.Fatalf("release: %v %+v", perr, rel)
	}
	if list, _ = svc.DeskList(ctx, client); len(list.Remote) != 0 {
		t.Fatalf("still on the desk: %+v", list)
	}
	// Clear takes a box's pane with the rest.
	if _, perr = svc.DeskPull(ctx, proto.DeskParams{Client: client, Remote: &remote}); perr != nil {
		t.Fatal(perr)
	}
	if perr := svc.DeskClear(ctx, proto.DeskClearParams{Client: client}); perr != nil {
		t.Fatal(perr)
	}
	if panes, _ := srv.WindowPanes(ctx, client.Overview); len(panes) != 1 {
		t.Fatalf("desk after clear: %+v", panes)
	}
}

// The desk following the cursor: the new pane comes first and the old one
// leaves after, so eg keeps desk_width; nothing is acknowledged by passing.
func TestDeskFollowKeepsEgsWidthAndAcknowledgesNothing(t *testing.T) {
	srv, svc, client, _ := deskFixture(t)
	ctx := context.Background()
	norns, fulla := agentNamed(t, svc, "main/norns"), agentNamed(t, svc, "other/fulla")
	width := func() string {
		w, _ := srv.Display(ctx, client.Pane, "#{pane_width}")
		return w
	}
	follow := func(id string) proto.DeskParams {
		return proto.DeskParams{AgentRef: proto.AgentRef{Agent: id}, Client: client, Follow: true}
	}
	if _, perr := svc.DeskPull(ctx, follow(norns.ID)); perr != nil {
		t.Fatal(perr)
	}
	want := width()
	if a := agentNamed(t, svc, "main/norns"); !a.AckAt.IsZero() {
		t.Fatalf("a follow acknowledged norns: %v", a.AckAt)
	}
	if _, perr := svc.DeskPull(ctx, follow(fulla.ID)); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := svc.DeskRelease(ctx, follow(norns.ID)); perr != nil {
		t.Fatal(perr)
	}
	if got := width(); got != want {
		t.Fatalf("replacing the following pane moved eg: %s, was %s", got, want)
	}
	panes, err := srv.WindowPanes(ctx, client.Overview)
	if err != nil || len(panes) != 2 {
		t.Fatalf("desk after the swap: %v %+v", err, panes)
	}
	if active, _ := srv.Display(ctx, client.Overview, "#{pane_id}"); active != client.Pane {
		t.Fatalf("the keys left eg: %s", active)
	}
	if name, _ := srv.Display(ctx, norns.PaneID, "#{session_name}:#{window_name}"); name != "main:norns" {
		t.Fatalf("norns released to %s", name)
	}
}

// The desk following the cursor down a session leaves it as it found it:
// the windows in their order and every row in its place meanwhile.
func TestDeskFollowKeepsTheSessionsOrder(t *testing.T) {
	srv, svc, client, dir := deskFixture(t)
	ctx := context.Background()
	for _, name := range []string{"zeta", "alpha"} {
		if _, err := srv.NewWindow(ctx, "main", name, dir, "sleep 300", nil); err != nil {
			t.Fatal(err)
		}
	}
	svc.Reconcile(ctx)
	windows := func() string {
		ids, err := srv.WindowIDs(ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, id := range ids {
			name, _ := srv.Display(ctx, id, "#{window_name}")
			names = append(names, name)
		}
		return strings.Join(names, " ")
	}
	indices := func() [3]int {
		var out [3]int
		for i, name := range []string{"main/norns", "main/zeta", "main/alpha"} {
			out[i] = agentNamed(t, svc, name).Index
		}
		return out
	}
	follow := func(name string) proto.DeskParams {
		return proto.DeskParams{AgentRef: proto.AgentRef{Agent: agentNamed(t, svc, name).ID}, Client: client, Follow: true}
	}
	wantWindows, wantIdx := windows(), indices()
	step := func(pull, release string) {
		t.Helper()
		if _, perr := svc.DeskPull(ctx, follow(pull)); perr != nil {
			t.Fatal(perr)
		}
		svc.Reconcile(ctx)
		if got := indices(); got != wantIdx {
			t.Fatalf("rows moved after pulling %s: %v, was %v", pull, got, wantIdx)
		}
		if release != "" {
			if _, perr := svc.DeskRelease(ctx, follow(release)); perr != nil {
				t.Fatal(perr)
			}
			svc.Reconcile(ctx)
			if got := indices(); got != wantIdx {
				t.Fatalf("rows moved after releasing %s: %v, was %v", release, got, wantIdx)
			}
		}
	}
	step("main/norns", "")
	step("main/zeta", "main/norns")
	step("main/alpha", "main/zeta")
	if _, perr := svc.DeskRelease(ctx, follow("main/alpha")); perr != nil {
		t.Fatal(perr)
	}
	if got := windows(); got != wantWindows {
		t.Fatalf("window order after following: %q, was %q", got, wantWindows)
	}
}

// A place is a position, whatever tmux numbers the windows: here a server
// without renumber-windows, one window just back from the desk at index 2
// and another still away at place 1.
func TestHomePlacesStepOverPanesOnTheDesk(t *testing.T) {
	cand := func(pane string, idx int, desk string) candidate {
		return candidate{Pane: tmux.Pane{PaneID: pane, WindowIdx: idx}, Desk: desk}
	}
	got := homePlaces([]candidate{cand("%3", 3, ""), cand("%1", 9, "@1"), cand("%0", 2, ""), cand("%2", 5, "")}, map[string]*model.Agent{"%1": {Index: 1}})
	want := map[string]int{"%0": 0, "%3": 2, "%2": 3}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("places %v, want %v", got, want)
	}
}
