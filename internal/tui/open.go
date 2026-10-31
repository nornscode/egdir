package tui

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/nornscode/egdir/internal/config"
)

// `o` opens a directory outside the terminal: the selected window's, the
// thread's, or the workspace's. On this machine that is the OS opener, Finder
// on a Mac. On a box it is VS Code over ssh, the one file manager that shows a
// remote checkout as it is; [defaults] open and open_remote override both. A
// directory inside a managed container is reachable from neither.

// openTarget is the directory the selected row stands for, or why there is none.
func (m *Model) openTarget() (string, string) {
	e := m.env()
	if e == nil || m.cursor < 0 || m.cursor >= len(m.rows) {
		return "", "nothing selected"
	}
	r := m.rows[m.cursor]
	var dir, wsID string
	switch {
	case r.agent != nil:
		dir, wsID = r.agent.Dir, r.agent.WorkspaceID
	case r.thread != nil:
		dir, wsID = r.thread.Dir, r.thread.WorkspaceID
	case r.wsID != "":
		wsID = r.wsID
		for _, ws := range e.state.Workspaces {
			if ws.ID == wsID {
				dir = ws.Location
			}
		}
	default:
		return "", "no directory on this row"
	}
	if m.workspaceKind(e, wsID) == "managed" {
		return "", "inside a container; nothing here can open it"
	}
	if dir == "" {
		return "", "no directory recorded"
	}
	return dir, ""
}

// openArgv is the command that opens dir: locally, or on host over ssh.
// It returns the command's name for the flash, or why there is none.
func openArgv(cfg config.Config, local bool, host, dir, goos string, lookPath func(string) (string, error)) ([]string, string, string) {
	expand := func(tmpl string) []string {
		var out []string
		for _, a := range strings.Fields(tmpl) {
			out = append(out, strings.NewReplacer("{dir}", dir, "{host}", host).Replace(a))
		}
		return out
	}
	if local {
		if cfg.Defaults.Open != "" {
			argv := expand(cfg.Defaults.Open)
			return argv, argv[0], ""
		}
		switch goos {
		case "darwin":
			return []string{"open", dir}, "Finder", ""
		default:
			if _, err := lookPath("xdg-open"); err == nil {
				return []string{"xdg-open", dir}, "the file manager", ""
			}
		}
		return nil, "", "no opener on this machine; set [defaults] open in eg.toml"
	}
	if cfg.Defaults.OpenRemote != "" {
		argv := expand(cfg.Defaults.OpenRemote)
		return argv, argv[0], ""
	}
	if _, err := lookPath("code"); err == nil {
		return []string{"code", "--remote", "ssh-remote+" + host, dir}, "VS Code", ""
	}
	return nil, "", "nothing here opens a directory on " + host + "; install VS Code or set [defaults] open_remote in eg.toml"
}

// openDir runs the opener for the selected row, off the UI thread.
func (m *Model) openDir() tea.Cmd {
	dir, why := m.openTarget()
	if why != "" {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s", why)} }
	}
	e := m.env()
	host := ""
	if e.Box != nil {
		host = e.Box.Host
	}
	argv, name, why := openArgv(m.cfg, e.Box == nil, host, dir, runtime.GOOS, exec.LookPath)
	if why != "" {
		return func() tea.Msg { return errMsg{fmt.Errorf("%s", why)} }
	}
	return func() tea.Msg {
		cmd := exec.Command(argv[0], argv[1:]...)
		if err := cmd.Start(); err != nil {
			return errMsg{fmt.Errorf("%s: %v", argv[0], err)}
		}
		go func() { _ = cmd.Wait() }()
		return flashMsg("opened " + dir + " in " + name)
	}
}
