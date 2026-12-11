package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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
	if _, err := srv.NewWindow(ctx, "main", "orion", dir, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewSession(ctx, "other", "ember", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	_ = srv.KeepOnExit(ctx, "other:ember")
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
	orion, ember := agentNamed(t, svc, "main/orion"), agentNamed(t, svc, "other/ember")

	res, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: orion.ID}, Client: client})
	if perr != nil || !res.Pulled {
		t.Fatalf("pull orion: %v %+v", perr, res)
	}
	if res, perr = svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: ember.ID}, Client: client, Select: true}); perr != nil || !res.Pulled {
		t.Fatalf("pull ember: %v %+v", perr, res)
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
		case orion.PaneID:
			if p.Home != "main" || p.Name != "orion" {
				t.Fatalf("orion marks: %+v", p)
			}
		case ember.PaneID:
			if p.Home != "other" || p.Name != "ember" {
				t.Fatalf("ember marks: %+v", p)
			}
			if roe, _ := srv.Display(ctx, p.PaneID, "#{remain-on-exit}"); roe != "on" {
				t.Fatalf("remain-on-exit lost on the way: %q", roe)
			}
		default:
			t.Fatalf("unexpected pane on the desk: %+v", p)
		}
	}
	if active, _ := srv.Display(ctx, client.Overview, "#{pane_id}"); active != ember.PaneID {
		t.Fatalf("Select did not put the keys in ember's pane: %s", active)
	}
	// "other" lost its only window to the desk and lives on through the hold window.
	if !srv.HasSession(ctx, "other") {
		t.Fatal("session other ended")
	}

	// Discovery keeps both agents, under their workspaces, live, on the desk.
	svc.Reconcile(ctx)
	n, f := agentNamed(t, svc, "main/orion"), agentNamed(t, svc, "other/ember")
	if n.ID != orion.ID || f.ID != ember.ID {
		t.Fatalf("records replaced: %s→%s %s→%s", orion.ID, n.ID, ember.ID, f.ID)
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
	if perr := svc.Report(ctx, proto.ReportParams{Workspace: "other", Window: "ember", Event: "Notification", Message: "may I?", At: time.Now()}); perr != nil {
		t.Fatal(perr)
	}
	if f = agentNamed(t, svc, "other/ember"); f.Activity != model.ActivityWaiting {
		t.Fatalf("report on a desk pane: %+v", f)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if st, _ := srv.Display(ctx, ember.PaneID, "#{@eg_state}"); st == "waiting !" {
			break
		}
		if time.Now().After(deadline) {
			st, _ := srv.Display(ctx, ember.PaneID, "#{@eg_state}")
			t.Fatalf("border state: %q", st)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Release ember: back in "other" under its name, the hold window gone.
	if _, perr := svc.DeskRelease(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: ember.ID}}); perr != nil {
		t.Fatal(perr)
	}
	svc.Reconcile(ctx)
	f = agentNamed(t, svc, "other/ember")
	if f.Desk != "" || f.PaneID != ember.PaneID {
		t.Fatalf("after release: %+v", f)
	}
	if name, _ := srv.Display(ctx, ember.PaneID, "#{session_name}:#{window_name}"); name != "other:ember" {
		t.Fatalf("released to %s", name)
	}
	if ids, _ := srv.WindowIDs(ctx, "other"); len(ids) != 1 {
		t.Fatalf("hold window still there: %v", ids)
	}
	if home, _ := srv.Display(ctx, ember.PaneID, "#{@eg_home}"); home != "" {
		t.Fatalf("@eg_home not cleared: %q", home)
	}

	// Kill on the desk takes the pane and leaves eg's.
	if _, perr := svc.Kill(ctx, orion.ID); perr != nil {
		t.Fatal(perr)
	}
	panes, _ = srv.WindowPanes(ctx, client.Overview)
	if len(panes) != 1 || panes[0].PaneID != client.Pane {
		t.Fatalf("after kill: %+v", panes)
	}
	svc.Reconcile(ctx)
	if n = agentNamed(t, svc, "main/orion"); n.Lifecycle != model.LifecycleGone {
		t.Fatalf("killed agent: %s", n.Lifecycle)
	}
}

func TestDeskClearAndOrphanSweep(t *testing.T) {
	srv, svc, client, _ := deskFixture(t)
	ctx := context.Background()
	orion, ember := agentNamed(t, svc, "main/orion"), agentNamed(t, svc, "other/ember")
	for _, id := range []string{orion.ID, ember.ID} {
		if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: id}, Client: client}); perr != nil {
			t.Fatal(perr)
		}
	}
	// Rename on the desk is the pane's name, and the window's on release.
	if _, perr := svc.Rename(ctx, proto.RenameParams{AgentRef: proto.AgentRef{Agent: orion.ID}, Name: "orion2"}); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := svc.Move(ctx, proto.MoveParams{AgentRef: proto.AgentRef{Agent: orion.ID}, Delta: 1}); perr == nil {
		t.Fatal("move on the desk should refuse")
	}
	if perr := svc.DeskClear(ctx, proto.DeskClearParams{Client: client}); perr != nil {
		t.Fatal(perr)
	}
	svc.Reconcile(ctx)
	if name, _ := srv.Display(ctx, orion.PaneID, "#{session_name}:#{window_name}"); name != "main:orion2" {
		t.Fatalf("orion released to %s", name)
	}
	if a := agentNamed(t, svc, "main/orion2"); a.ID != orion.ID || a.Desk != "" {
		t.Fatalf("after clear: %+v", a)
	}
	if name, _ := srv.Display(ctx, ember.PaneID, "#{session_name}:#{window_name}"); name != "other:ember" {
		t.Fatalf("ember released to %s", name)
	}
	if panes, _ := srv.WindowPanes(ctx, client.Overview); len(panes) != 1 {
		t.Fatalf("desk after clear: %+v", panes)
	}

	// eg dies with agents on its desk: the next poll gives them back.
	if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: ember.ID}, Client: client}); perr != nil {
		t.Fatal(perr)
	}
	if err := srv.KillPane(ctx, client.Pane); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	if name, _ := srv.Display(ctx, ember.PaneID, "#{session_name}:#{window_name}"); name != "other:ember" {
		t.Fatalf("orphaned pane not released: %s", name)
	}
	if a := agentNamed(t, svc, "other/ember"); a.Desk != "" || a.Lifecycle != model.LifecycleLive {
		t.Fatalf("after the sweep: %+v", a)
	}
}

// A box's agent comes onto the desk as a pane running its ssh attach (a
// sleep stands in for the ssh), sits beside a local agent, is not taken
// for an agent of this machine, and goes when released or cleared.
func TestDeskPullsABoxAgentAsAPane(t *testing.T) {
	srv, svc, client, _ := deskFixture(t)
	ctx := context.Background()
	orion := agentNamed(t, svc, "main/orion")
	if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: orion.ID}, Client: client}); perr != nil {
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
	orion, ember := agentNamed(t, svc, "main/orion"), agentNamed(t, svc, "other/ember")
	width := func() string {
		w, _ := srv.Display(ctx, client.Pane, "#{pane_width}")
		return w
	}
	follow := func(id string) proto.DeskParams {
		return proto.DeskParams{AgentRef: proto.AgentRef{Agent: id}, Client: client, Follow: true}
	}
	if _, perr := svc.DeskPull(ctx, follow(orion.ID)); perr != nil {
		t.Fatal(perr)
	}
	want := width()
	if a := agentNamed(t, svc, "main/orion"); !a.AckAt.IsZero() {
		t.Fatalf("a follow acknowledged orion: %v", a.AckAt)
	}
	if _, perr := svc.DeskPull(ctx, follow(ember.ID)); perr != nil {
		t.Fatal(perr)
	}
	if _, perr := svc.DeskRelease(ctx, follow(orion.ID)); perr != nil {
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
	if name, _ := srv.Display(ctx, orion.PaneID, "#{session_name}:#{window_name}"); name != "main:orion" {
		t.Fatalf("orion released to %s", name)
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
		for i, name := range []string{"main/orion", "main/zeta", "main/alpha"} {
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
	step("main/orion", "")
	step("main/zeta", "main/orion")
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

// The stage on a private tmux server, in sessions of the test's own: eg's
// window is "desk:eg" (a sleep stands in for eg, and for the placeholder),
// an agent "orion" sits beside it in "desk", and "other" holds "ember".
func stageFixture(t *testing.T) (tmux.Server, *Service, proto.ClientInfo) {
	t.Helper()
	srv := testServer(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := srv.NewSession(ctx, "desk", "eg", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewWindow(ctx, "desk", "orion", dir, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewSession(ctx, "other", "ember", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	egWin, _ := srv.Display(ctx, "desk:eg", "#{window_id}")
	egPane, _ := srv.Display(ctx, "desk:eg", "#{pane_id}")
	_ = srv.SetPaneOption(ctx, egPane, optDesk, "1")
	svc, st := testService(t, srv, dir)
	t.Cleanup(func() { st.Close() })
	client := proto.ClientInfo{TTY: "/dev/pts/none", Overview: egWin, Pane: egPane}
	res, perr := svc.DeskStage(ctx, proto.DeskStageParams{Client: client})
	if perr != nil || !res.Pulled || res.Target == "" {
		t.Fatalf("stage: %v %+v", perr, res)
	}
	svc.Reconcile(ctx)
	return srv, svc, client
}

// deskLayout is eg's width and the panes of the desk window, left to right
// and top to bottom, each as "id left,top widthxheight", the stage as "stage".
func deskLayout(t *testing.T, srv tmux.Server, client proto.ClientInfo) (int, []string) {
	t.Helper()
	ctx := context.Background()
	w, err := srv.Display(ctx, client.Pane, "#{pane_width}")
	if err != nil {
		t.Fatal(err)
	}
	width, _ := strconv.Atoi(w)
	out, err := (tmux.ExecRunner{}).Run(ctx, srv.Argv("list-panes", "-t", client.Overview, "-F", "#{?#{@eg_stage},stage,#{pane_id}} #{pane_left},#{pane_top} #{pane_width}x#{pane_height}"))
	if err != nil {
		t.Fatal(err)
	}
	return width, strings.Fields(strings.ReplaceAll(strings.TrimSpace(out), " ", "_"))
}

func TestStageIsBesideEgAfterOpen(t *testing.T) {
	srv, svc, client := stageFixture(t)
	ctx := context.Background()
	width, panes := deskLayout(t, srv, client)
	if width != svc.cfg.Tmux.DeskWidth || len(panes) != 2 || !strings.HasPrefix(panes[1], "stage_") {
		t.Fatalf("after open: eg %d, panes %v", width, panes)
	}
	if active, _ := srv.Display(ctx, client.Overview, "#{pane_id}"); active != client.Pane {
		t.Fatalf("the keys are in %s, not eg", active)
	}
	if b, _ := srv.Display(ctx, client.Overview, "#{pane-border-status}"); b != "top" {
		t.Fatalf("no border row: %q", b)
	}
	// Asking again finds it; a window eg shares is left as it is.
	res, perr := svc.DeskStage(ctx, proto.DeskStageParams{Client: client})
	if perr != nil || res.Pulled || res.Target == "" {
		t.Fatalf("second ask: %v %+v", perr, res)
	}
	if _, panes = deskLayout(t, srv, client); len(panes) != 2 {
		t.Fatalf("a second stage: %v", panes)
	}
	shared, _ := srv.NewWindow(ctx, "desk", "mine", "", "sleep 300", nil)
	sharedEg, _ := srv.Display(ctx, shared, "#{pane_id}")
	if _, err := srv.SplitPane(ctx, sharedEg, "", "sleep 300", true, 0); err != nil {
		t.Fatal(err)
	}
	_ = srv.SetPaneOption(ctx, sharedEg, optDesk, "1")
	res, perr = svc.DeskStage(ctx, proto.DeskStageParams{Client: proto.ClientInfo{Overview: shared, Pane: sharedEg}})
	if perr != nil || res.Target != "" {
		t.Fatalf("shared window: %v %+v", perr, res)
	}
	if ps, _ := srv.WindowPanes(ctx, shared); len(ps) != 2 {
		t.Fatalf("shared window changed: %+v", ps)
	}

	// From a plain terminal the window opens with the stage already there,
	// eg on the left at its width and the keys in it.
	exe := filepath.Join(t.TempDir(), "eg") // eg and eg stage, both a sleep
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexec sleep 300\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	egPane, err := srv.OpenDeskWindow(ctx, "other", "eg", exe, 40)
	if err != nil {
		t.Fatal(err)
	}
	win, _ := srv.Display(ctx, egPane, "#{window_id}")
	ps, _ := srv.WindowPanes(ctx, win)
	if len(ps) != 2 || ps[0].PaneID != egPane || !ps[0].IsDesk || !ps[1].Stage || !ps[0].Staged {
		t.Fatalf("opened window: %+v", ps)
	}
	if w, _ := srv.Display(ctx, egPane, "#{pane_width}"); w != "40" {
		t.Fatalf("eg opened %s wide", w)
	}
	if active, _ := srv.Display(ctx, win, "#{pane_id}"); active != egPane {
		t.Fatalf("the keys are in %s", active)
	}
}

// eg's width is the same before a pull, after it, with a pin splitting the
// stage beside a follow, and after the last release, which brings the
// placeholder back in the pane's place. The list never shows it.
func TestStageKeepsEgsWidthAcrossPullAndRelease(t *testing.T) {
	srv, svc, client := stageFixture(t)
	ctx := context.Background()
	orion, ember := agentNamed(t, svc, "desk/orion"), agentNamed(t, svc, "other/ember")
	width, before := deskLayout(t, srv, client)
	stageAt := strings.TrimPrefix(before[1], "stage_")
	noStageListed := func(when string) {
		t.Helper()
		svc.Reconcile(ctx)
		stage := srv.StagePane(ctx, client.Overview)
		for _, a := range svc.State().Agents {
			if a.Lifecycle == model.LifecycleGone {
				continue
			}
			if a.PaneID == client.Pane || (stage != "" && a.PaneID == stage) || (a.PaneID != orion.PaneID && a.PaneID != ember.PaneID) {
				t.Fatalf("%s: %s listed on pane %s (stage %s)", when, a.Name, a.PaneID, stage)
			}
		}
	}
	noStageListed("after open")
	same := func(when string) []string {
		t.Helper()
		w, panes := deskLayout(t, srv, client)
		if w != width {
			t.Fatalf("%s: eg is %d wide, was %d (%v)", when, w, width, panes)
		}
		return panes
	}

	// A follow takes the stage's place and size.
	if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: orion.ID}, Client: client, Follow: true}); perr != nil {
		t.Fatal(perr)
	}
	panes := same("after the pull")
	if len(panes) != 2 || panes[1] != orion.PaneID+"_"+stageAt {
		t.Fatalf("orion is not where the stage was: %v, stage at %s", panes, stageAt)
	}
	noStageListed("after the pull")
	if a := agentNamed(t, svc, "desk/orion"); a.Desk != client.Overview {
		t.Fatalf("orion not on the desk: %+v", a)
	}

	// A pin splits the stage as it splits the desk.
	if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: ember.ID}, Client: client}); perr != nil {
		t.Fatal(perr)
	}
	if panes = same("with a pin"); len(panes) != 3 {
		t.Fatalf("with a pin: %v", panes)
	}
	if !strings.HasPrefix(panes[1], orion.PaneID+"_") || !strings.HasPrefix(panes[2], ember.PaneID+"_") {
		t.Fatalf("not one column, orion over ember: %v", panes)
	}
	noStageListed("with a pin")

	// The follow goes; the pin stays and fills the column.
	if _, perr := svc.DeskRelease(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: orion.ID}, Client: client, Follow: true}); perr != nil {
		t.Fatal(perr)
	}
	if panes = same("after the follow left"); len(panes) != 2 || panes[1] != ember.PaneID+"_"+stageAt {
		t.Fatalf("after the follow left: %v", panes)
	}

	// The last release brings the placeholder back, where the pane was.
	if _, perr := svc.DeskRelease(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: ember.ID}, Client: client}); perr != nil {
		t.Fatal(perr)
	}
	if panes = same("after the last release"); len(panes) != 2 || panes[1] != before[1] {
		t.Fatalf("the placeholder is not back: %v, was %v", panes, before)
	}
	if name, _ := srv.Display(ctx, ember.PaneID, "#{session_name}:#{window_name}"); name != "other:ember" {
		t.Fatalf("ember released to %s", name)
	}
	if ids, _ := srv.WindowIDs(ctx, "other"); len(ids) != 1 {
		t.Fatalf("other keeps a hold or a stage: %v", ids)
	}
	if name, _ := srv.Display(ctx, orion.PaneID, "#{session_name}:#{window_name}"); name != "desk:orion" {
		t.Fatalf("orion released to %s", name)
	}
	noStageListed("after the last release")
	if st, _ := srv.Display(ctx, ember.PaneID, "#{@eg_stage}"); st != "" {
		t.Fatalf("ember took the stage's mark: %q", st)
	}
}

// Every other way the last pane leaves puts the placeholder back too: a
// kill, a box's attach released, desk.clear. Quitting takes it with eg, a
// stage that went by accident comes back on the next poll, and one whose eg
// is gone goes.
func TestStageComesBackAndGoesWithEg(t *testing.T) {
	srv, svc, client := stageFixture(t)
	ctx := context.Background()
	orion := agentNamed(t, svc, "desk/orion")
	width, before := deskLayout(t, srv, client)
	back := func(when string) {
		t.Helper()
		w, panes := deskLayout(t, srv, client)
		if w != width || len(panes) != 2 || panes[1] != before[1] {
			t.Fatalf("%s: eg %d (was %d), panes %v (were %v)", when, w, width, panes, before)
		}
	}
	pull := func(id string) {
		t.Helper()
		if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: id}, Client: client}); perr != nil {
			t.Fatal(perr)
		}
	}

	ember := agentNamed(t, svc, "other/ember")
	pull(ember.ID)
	if _, perr := svc.Kill(ctx, ember.ID); perr != nil {
		t.Fatal(perr)
	}
	back("after a kill")
	svc.Reconcile(ctx)
	if a := agentNamed(t, svc, "other/ember"); a.Lifecycle != model.LifecycleGone {
		t.Fatalf("killed on the desk: %+v", a)
	}

	remote := proto.DeskRemote{Host: "box", Agent: "ag_box1", Name: "fix-login", Session: "eg-vbox1", Argv: []string{"sleep", "300"}}
	if _, perr := svc.DeskPull(ctx, proto.DeskParams{Client: client, Remote: &remote}); perr != nil {
		t.Fatal(perr)
	}
	if _, panes := deskLayout(t, srv, client); len(panes) != 2 || strings.HasPrefix(panes[1], "stage_") {
		t.Fatalf("the box's attach is not in the stage's place: %v", panes)
	}
	if _, perr := svc.DeskRelease(ctx, proto.DeskParams{Client: client, Remote: &proto.DeskRemote{Host: "box", Agent: "ag_box1"}}); perr != nil {
		t.Fatal(perr)
	}
	back("after the box's release")
	if list, _ := svc.DeskList(ctx, client); len(list.Remote) != 0 {
		t.Fatalf("the stage kept the box's mark: %+v", list)
	}

	pull(orion.ID)
	if perr := svc.DeskClear(ctx, proto.DeskClearParams{Client: client}); perr != nil {
		t.Fatal(perr)
	}
	back("after desk.clear")

	// The stage killed by hand comes back with the next poll.
	_ = srv.KillPane(ctx, srv.StagePane(ctx, client.Overview))
	svc.Reconcile(ctx)
	if w, panes := deskLayout(t, srv, client); w != width || len(panes) != 2 || !strings.HasPrefix(panes[1], "stage_") {
		t.Fatalf("the stage did not come back: %d %v", w, panes)
	}

	// Quitting takes it, and the poll leaves eg's window alone after.
	pull(orion.ID)
	if perr := svc.DeskClear(ctx, proto.DeskClearParams{Client: client, Quit: true}); perr != nil {
		t.Fatal(perr)
	}
	svc.Reconcile(ctx)
	if ps, _ := srv.WindowPanes(ctx, client.Overview); len(ps) != 1 || ps[0].PaneID != client.Pane {
		t.Fatalf("after quitting: %+v", ps)
	}
	if name, _ := srv.Display(ctx, orion.PaneID, "#{session_name}:#{window_name}"); name != "desk:orion" {
		t.Fatalf("orion released to %s", name)
	}

	// eg dies beside its stage: the poll takes the stage, and the window with it.
	if _, perr := svc.DeskStage(ctx, proto.DeskStageParams{Client: client}); perr != nil {
		t.Fatal(perr)
	}
	_ = srv.KillPane(ctx, client.Pane)
	svc.Reconcile(ctx)
	if ids, _ := srv.WindowIDs(ctx, "desk"); len(ids) != 1 {
		t.Fatalf("eg's window outlived eg: %v", ids)
	}
}

// A follow takes the following pane's place: across three follows the
// stage's column keeps its shape, with a pin below it keeping its own, and
// each pane the follow passes goes home. A box's attach is replaced the
// same way. When the cursor rests on nothing, the following pane leaves:
// the pin fills the column, and without one the placeholder is back.
func TestFollowSwapsIntoTheFollowingPanesPlace(t *testing.T) {
	srv, svc, client := stageFixture(t)
	ctx := context.Background()
	if _, err := srv.NewWindow(ctx, "desk", "odin", "", "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewWindow(ctx, "other", "loki", "", "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	orion, ember := agentNamed(t, svc, "desk/orion"), agentNamed(t, svc, "other/ember")
	odin, loki := agentNamed(t, svc, "desk/odin"), agentNamed(t, svc, "other/loki")
	width, before := deskLayout(t, srv, client)
	at := func(pane string) string { return strings.SplitN(pane, "_", 2)[1] }
	stageAt := at(before[1])
	follow := func(id, replace string) {
		t.Helper()
		p := proto.DeskParams{AgentRef: proto.AgentRef{Agent: id}, Client: client, Follow: true}
		if replace != "" {
			p.Replace = &proto.DeskReplace{Agent: replace}
		}
		if _, perr := svc.DeskPull(ctx, p); perr != nil {
			t.Fatal(perr)
		}
	}
	shape := func(when string, want ...string) {
		t.Helper()
		w, panes := deskLayout(t, srv, client)
		if w != width || len(panes) != len(want)+1 {
			t.Fatalf("%s: eg %d (was %d), panes %v", when, w, width, panes)
		}
		for i, s := range want {
			if panes[i+1] != s {
				t.Fatalf("%s: pane %d is %s, want %s (all %v)", when, i+1, panes[i+1], s, panes)
			}
		}
	}
	home := func(a proto.AgentView, want string) {
		t.Helper()
		if name, _ := srv.Display(ctx, a.PaneID, "#{session_name}:#{window_name}"); name != want {
			t.Fatalf("%s is at %s, want %s", a.Name, name, want)
		}
		if got := agentNamed(t, svc, a.Name); got.Desk != "" {
			t.Fatalf("%s still on the desk: %+v", a.Name, got)
		}
	}

	follow(orion.ID, "")
	shape("first follow", orion.PaneID+"_"+stageAt)
	follow(ember.ID, orion.ID)
	shape("second follow", ember.PaneID+"_"+stageAt)
	home(orion, "desk:orion")
	follow(odin.ID, ember.ID)
	shape("third follow", odin.PaneID+"_"+stageAt)
	home(ember, "other:ember")
	if got := agentNamed(t, svc, "desk/odin"); got.Desk != client.Overview {
		t.Fatalf("odin not on the desk: %+v", got)
	}
	if ids, _ := srv.WindowIDs(ctx, "desk"); len(ids) != 2 {
		t.Fatalf("desk keeps a stage or a hold: %v", ids) // eg's window and orion
	}

	// A pin splits the column; follows past it change only the follow's pane.
	if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: loki.ID}, Client: client}); perr != nil {
		t.Fatal(perr)
	}
	_, panes := deskLayout(t, srv, client)
	if len(panes) != 3 || !strings.HasPrefix(panes[1], odin.PaneID+"_") || !strings.HasPrefix(panes[2], loki.PaneID+"_") {
		t.Fatalf("with a pin: %v", panes)
	}
	top, pin := at(panes[1]), panes[2]
	follow(orion.ID, odin.ID)
	shape("follow beside a pin", orion.PaneID+"_"+top, pin)
	home(odin, "desk:odin")
	follow(ember.ID, orion.ID)
	shape("second follow beside a pin", ember.PaneID+"_"+top, pin)
	remote := proto.DeskRemote{Host: "box", Agent: "ag_box1", Name: "fix-login", Session: "eg-vbox1", Argv: []string{"sleep", "300"}}
	if _, perr := svc.DeskPull(ctx, proto.DeskParams{Client: client, Remote: &remote, Follow: true, Replace: &proto.DeskReplace{Agent: ember.ID}}); perr != nil {
		t.Fatal(perr)
	}
	_, panes = deskLayout(t, srv, client)
	if len(panes) != 3 || at(panes[1]) != top || panes[2] != pin || strings.HasPrefix(panes[1], "stage_") {
		t.Fatalf("the box's attach is not in the follow's place: %v", panes)
	}
	home(ember, "other:ember")
	if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: odin.ID}, Client: client, Follow: true, Replace: &proto.DeskReplace{Remote: &proto.DeskRemote{Host: "box", Agent: "ag_box1"}}}); perr != nil {
		t.Fatal(perr)
	}
	shape("a follow past the box's attach", odin.PaneID+"_"+top, pin)
	if list, _ := svc.DeskList(ctx, client); len(list.Remote) != 0 {
		t.Fatalf("the box's attach outlived its follow: %+v", list)
	}

	// The cursor rests on a workspace: the follow goes, the pin stays.
	if _, perr := svc.DeskRelease(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: odin.ID}, Client: client, Follow: true}); perr != nil {
		t.Fatal(perr)
	}
	shape("after a rest with a pin", loki.PaneID+"_"+stageAt)
	if got := agentNamed(t, svc, "other/loki"); got.Desk != client.Overview {
		t.Fatalf("the pin left: %+v", got)
	}

	// Without the pin, a follow and a rest on a workspace: the placeholder.
	if _, perr := svc.DeskRelease(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: loki.ID}, Client: client}); perr != nil {
		t.Fatal(perr)
	}
	follow(orion.ID, "")
	if _, perr := svc.DeskRelease(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: orion.ID}, Client: client, Follow: true}); perr != nil {
		t.Fatal(perr)
	}
	shape("after a rest on a workspace", before[1])
	home(orion, "desk:orion")
	home(loki, "other:loki")
}

// A pane marked for a desk but still alone in its own window at home is a
// pull or a release between its steps: the sweep leaves it to finish. It
// used to release it mid-swap, and the pane stayed on the desk with no
// marks, its row renamed after eg's window.
func TestSweepLeavesAPullInFlight(t *testing.T) {
	srv, svc, _, _ := deskFixture(t)
	ctx := context.Background()
	orion := agentNamed(t, svc, "main/orion")
	for name, value := range map[string]string{optHome: "main", optName: "orion"} {
		if err := srv.SetPaneOption(ctx, orion.PaneID, name, value); err != nil {
			t.Fatal(err)
		}
	}
	svc.Reconcile(ctx)
	if home, _ := srv.Display(ctx, orion.PaneID, "#{@eg_home}"); home != "main" {
		t.Fatalf("the sweep released a pull in flight: home %q", home)
	}
}

// The drawer under the stage, and the live shell it holds, keep their
// heights as panes come onto the stage, spread, and leave.
func TestDrawerKeepsItsHeight(t *testing.T) {
	srv, svc, client := stageFixture(t)
	ctx := context.Background()
	orion, ember := agentNamed(t, svc, "desk/orion"), agentNamed(t, svc, "other/ember")
	drawer, err := srv.OpenDrawer(ctx, srv.StagePane(ctx, client.Overview), "sleep 300", 10)
	if err != nil {
		t.Fatal(err)
	}
	shell, err := srv.OpenDrawer(ctx, drawer, "sleep 300", 7)
	if err != nil {
		t.Fatal(err)
	}
	heights := func(when string) {
		t.Helper()
		d, _ := srv.Display(ctx, drawer, "#{pane_height}")
		s, _ := srv.Display(ctx, shell, "#{pane_height}")
		if d != "2" || s != "7" {
			_, panes := deskLayout(t, srv, client)
			t.Fatalf("%s: drawer %s and shell %s rows, not 2 and 7 (%v)", when, d, s, panes)
		}
	}
	heights("opened")
	for _, a := range []proto.AgentView{orion, ember} {
		if _, perr := svc.DeskPull(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: a.ID}, Client: client}); perr != nil {
			t.Fatal(perr)
		}
		heights("after pulling " + a.Name)
	}
	n, _ := srv.Display(ctx, orion.PaneID, "#{pane_height}")
	f, _ := srv.Display(ctx, ember.PaneID, "#{pane_height}")
	nn, _ := strconv.Atoi(n)
	ff, _ := strconv.Atoi(f)
	if nn < 2 || nn-ff > 1 || ff-nn > 1 {
		t.Fatalf("the stage's panes are not spread evenly: %s and %s rows", n, f)
	}
	if _, perr := svc.DeskRelease(ctx, proto.DeskParams{AgentRef: proto.AgentRef{Agent: ember.ID}, Client: client}); perr != nil {
		t.Fatal(perr)
	}
	heights("after releasing ember")
	srv.FitDrawer(ctx, map[string]int{drawer: 10})
	if d, _ := srv.Display(ctx, drawer, "#{pane_height}"); d != "2" {
		t.Fatalf("a fit naming only the drawer changed it: %s rows", d)
	}
}

// When the stage closes by itself the drawer under it takes its rows; the
// stage comes back over the drawer, which keeps the height eg gave it, and
// not as a sliver beside eg.
func TestStageComesBackOverTheDrawer(t *testing.T) {
	srv, svc, client := stageFixture(t)
	ctx := context.Background()
	stage := srv.StagePane(ctx, client.Overview)
	drawer, err := srv.OpenDrawer(ctx, stage, "sleep 300", 3)
	if err != nil {
		t.Fatal(err)
	}
	stageW, _ := srv.Display(ctx, stage, "#{pane_width}")
	if err := srv.KillPane(ctx, stage); err != nil {
		t.Fatal(err)
	}
	svc.sweepDesks(ctx)
	back := srv.StagePane(ctx, client.Overview)
	if back == "" {
		t.Fatal("no stage came back")
	}
	w, _ := srv.Display(ctx, back, "#{pane_width}")
	top, _ := srv.Display(ctx, back, "#{pane_top}")
	dtop, _ := srv.Display(ctx, drawer, "#{pane_top}")
	dh, _ := srv.Display(ctx, drawer, "#{pane_height}")
	bt, _ := strconv.Atoi(top)
	dt, _ := strconv.Atoi(dtop)
	if w != stageW || bt >= dt || dh != "3" {
		_, panes := deskLayout(t, srv, client)
		t.Fatalf("stage %sx at %d, drawer %s rows at %d; want the stage %s wide over a 3-row drawer (%v)", w, bt, dh, dt, stageW, panes)
	}
}
