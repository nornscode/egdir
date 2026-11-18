package tui

// The drawer's live shell: while the drawer is open on a desk and the
// selected thread has a shell, a pane under the stage's column runs a bare
// attach to it, as a box's agent on the desk is (f's viewer, through ssh
// for a box's). Moving the cursor to another thread shows that thread's
// shell in the same pane; folding the drawer, a thread with no shell, or
// the shell going onto the stage closes it, and its viewer goes back. s
// puts the keys in it, and prefix g brings them back; its border says so.

import (
	"context"
	"os/exec"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/tmux"
)

// shellShown is a live shell in the drawer, or why it is not.
type shellShown struct {
	key, pane, host, session string
	err                      error
}

// liveShell is what the drawer's live shell should show: the selected
// thread's shell while the drawer is open on a desk with its stage, unless
// the shell is on the desk already, where a second view of a local pane
// cannot be.
func (m *Model) liveShell() (*env, *proto.AgentView) {
	d := m.deskEnv()
	if !m.drawerUp || m.openShell == nil || d == nil || d.client.Pane == "" || m.stage == "" {
		return nil, nil
	}
	e, a := m.drawerShell()
	if a == nil || m.atDesk(a) || a.PaneID == "" && e.Box == nil {
		return nil, nil
	}
	return e, a
}

// shellLive says whether the drawer's body is the shell itself now.
func (m *Model) shellLive() bool { return m.shellPane != "" }

// syncShell makes the drawer's live shell show what liveShell says: opens
// it, points it at another shell, or closes it. One change at a time; the
// next Update looks again.
func (m *Model) syncShell() tea.Cmd {
	if m.shellBusy {
		return nil
	}
	e, a := m.liveShell()
	if a == nil {
		if m.shellPane != "" || m.shellKey != "" {
			return m.dropShell()
		}
		return nil
	}
	key := e.Name + "/" + a.ID
	if key == m.shellKey {
		return nil
	}
	c := m.dial(e)
	if c == nil {
		return nil
	}
	m.shellBusy = true
	release := m.releaseShellViewer()
	pane, egPane, box, id := m.shellPane, m.deskEnv().client.Pane, e.Box, a.ID
	open, respawn := m.openShell, m.respawnPane
	host := e.Name
	return func() tea.Msg {
		if release != nil {
			release()
		}
		var res proto.FocusResult
		if err := c("agent.focus", proto.FocusParams{AgentRef: proto.AgentRef{Agent: id}, Bare: true, Follow: true}, &res); err != nil {
			return shellShown{key: key, pane: pane, err: err}
		}
		if len(res.Argv) == 0 {
			return shellShown{key: key, pane: pane, err: errNoAttach}
		}
		argv := res.Argv
		if box != nil {
			argv = box.Wrap(argv)
		} else {
			// The viewer is on this tmux server; inside one of its panes tmux
			// will not attach while TMUX says it is nested.
			argv = append([]string{"env", "-u", "TMUX"}, argv...)
		}
		command := tmux.Quote(argv)
		var err error
		if pane == "" {
			pane, err = open(egPane, command, drawerOpen)
		} else if respawn != nil {
			err = respawn(pane, command)
		}
		if err != nil {
			_ = c("focus.release", proto.ReleaseParams{Session: res.Session}, nil)
			return shellShown{key: key, pane: pane, err: err}
		}
		return shellShown{key: key, pane: pane, host: host, session: res.Session}
	}
}

type shellErr string

func (e shellErr) Error() string { return string(e) }

const errNoAttach = shellErr("no attach handed out")

func (m *Model) shellShown(msg shellShown) tea.Cmd {
	m.shellBusy = false
	m.shellPane, m.shellKey = msg.pane, msg.key
	if msg.err != nil {
		m.setFlash("drawer shell: " + msg.err.Error())
		return nil
	}
	m.shellHost, m.shellSession = msg.host, msg.session
	return nil
}

// dropShell closes the live shell and gives its viewer back.
func (m *Model) dropShell() tea.Cmd {
	if m.shellPane != "" && m.killPane != nil {
		_ = m.killPane(m.shellPane)
	}
	m.shellPane, m.shellKey = "", ""
	release := m.releaseShellViewer()
	if release == nil {
		return nil
	}
	return func() tea.Msg { release(); return nil }
}

// releaseShellViewer forgets the live shell's viewer and returns what
// gives it back to its host, or nil when there is none.
func (m *Model) releaseShellViewer() func() {
	host, session := m.shellHost, m.shellSession
	m.shellHost, m.shellSession = "", ""
	if session == "" {
		return nil
	}
	for _, e := range m.envs {
		if e.Name == host {
			if c := m.dial(e); c != nil {
				return func() { _ = c("focus.release", proto.ReleaseParams{Session: session}, nil) }
			}
		}
	}
	return nil
}

// enterShell puts the keys in the drawer's live shell when it shows the
// selected thread's; false when it does not.
func (m *Model) enterShell() bool {
	if m.shellPane == "" || m.selectPane == nil {
		return false
	}
	e, a := m.drawerShell()
	if a == nil || e.Name+"/"+a.ID != m.shellKey {
		return false
	}
	return m.selectPane(m.shellPane) == nil
}

// refitDrawer gives the drawer's shell its height back after the window
// changed size, which tmux spreads among every pane.
func (m *Model) refitDrawer() tea.Cmd {
	if m.shellPane == "" || m.fitDrawer == nil {
		return nil
	}
	want := map[string]int{m.shellPane: drawerOpen}
	fit := m.fitDrawer
	return func() tea.Msg { fit(want); return nil }
}

func fitDrawerTmux(socket string) func(want map[string]int) {
	return func(want map[string]int) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tmux.Server{SocketName: socket}.FitDrawer(ctx, want)
	}
}

// openShellTmux opens the drawer's shell under the stage's column beside
// egPane, marked as eg's with its hint in its border.
func openShellTmux(socket string) func(egPane, command string, height int) (string, error) {
	return func(egPane, command string, height int) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s := tmux.Server{SocketName: socket}
		under := s.StageBottom(ctx, egPane)
		if under == "" {
			return "", shellErr("no stage beside eg to open the drawer under")
		}
		pane, err := s.OpenDrawer(ctx, under, command, height)
		if err == nil {
			_ = s.SetPaneOption(ctx, pane, tmux.OptHint, tmux.DrawerHint)
		}
		return pane, err
	}
}

// respawnTmux and selectPaneTmux are the live shell's tmux on eg's server.
func respawnTmux(socket string) func(pane, command string) error {
	return func(pane, command string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return tmux.Server{SocketName: socket}.RespawnPane(ctx, pane, "", command, nil)
	}
}

func selectPaneTmux(socket string) func(pane string) error {
	return func(pane string) error {
		args := []string{}
		if socket != "" {
			args = append(args, "-L", socket)
		}
		return exec.Command("tmux", append(args, "select-pane", "-t", pane)...).Run()
	}
}
