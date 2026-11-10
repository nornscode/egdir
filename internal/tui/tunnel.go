package tui

// Tunnels: t on a service row carries the service's port on its host to a
// port on this machine with ssh -L, and t again closes it. A tunnel lives
// while this TUI does. See docs/services.md.

import (
	"context"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/nornscode/egdir/internal/remote"
)

// liveTunnel is an open forward as the TUI holds it.
type liveTunnel struct {
	local int
	done  <-chan struct{}
	err   func() error
	close func()
}

// tunnelState is one row's tunnel: opening, or open.
type tunnelState struct {
	open *liveTunnel // nil while ssh is still coming up
}

type (
	tunnelMsg struct {
		key   string
		label string
		t     *liveTunnel
		err   error
	}
)

// forwardSSH opens a real ssh -L to port on the box.
func forwardSSH(box *remote.Target, port int) (*liveTunnel, error) {
	f, err := box.Forward(context.Background(), port, 0)
	if err != nil {
		return nil, err
	}
	return &liveTunnel{local: f.Local, done: f.Done(), err: f.Err, close: f.Close}, nil
}

// tunnelPort is the port on the host a row's service listens on, or 0 with
// why it cannot be carried from here.
func tunnelPort(it *item) (int, string) {
	if it == nil || (it.kind != "service" && it.kind != "server") {
		return 0, "no service selected"
	}
	switch {
	case it.kind == "server" && it.service.HostPort > 0:
		return it.service.HostPort, "" // a container's port as docker publishes it on the host
	case it.managed:
		return 0, fmt.Sprintf("%s is a managed workspace: bin/egdir-remote tunnel %s carries its ports", it.wsName, it.wsName)
	case it.kind == "server":
		return it.service.Port, ""
	}
	return it.own.Port, ""
}

// itemLabel names a service row the way eg tunnel does.
func itemLabel(it *item) string {
	switch {
	case it.kind == "service" && it.thread != "":
		return it.thread + "/" + it.own.Component
	case it.kind == "service":
		return it.wsName + "/" + it.own.Component
	}
	return fmt.Sprintf("%s/%d", it.wsName, it.service.Port)
}

func tunnelKey(it *item, port int) string {
	return fmt.Sprintf("%s/%s/%d", it.host, it.ws, port)
}

// rowTunnel is the tunnel of a service row, if it has one.
func (m *Model) rowTunnel(it *item) *tunnelState {
	port, why := tunnelPort(it)
	if why != "" {
		return nil
	}
	return m.tunnels[tunnelKey(it, port)]
}

func canTunnel(m *Model) (bool, string) {
	it := m.selectedItem()
	e := m.env()
	port, why := tunnelPort(it)
	if why != "" {
		return false, why
	}
	if e == nil || e.Box == nil {
		return false, fmt.Sprintf("%s is on this machine already: localhost:%d", itemLabel(it), port)
	}
	return true, ""
}

// toggleTunnel opens the selected service's tunnel, or closes the one it has.
func (m *Model) toggleTunnel() tea.Cmd {
	it, e := m.selectedItem(), m.env()
	port, _ := tunnelPort(it)
	key, label := tunnelKey(it, port), itemLabel(it)
	if ts := m.tunnels[key]; ts != nil {
		if ts.open == nil {
			return func() tea.Msg { return flashMsg(label + ": the tunnel is still opening") }
		}
		ts.open.close()
		delete(m.tunnels, key)
		return func() tea.Msg {
			return flashMsg(fmt.Sprintf("%s: tunnel on localhost:%d closed", label, ts.open.local))
		}
	}
	if m.tunnels == nil {
		m.tunnels = map[string]*tunnelState{}
	}
	m.tunnels[key] = &tunnelState{}
	forward, box := m.forward, e.Box
	m.flash, m.flashAt = label+": opening a tunnel to "+box.Host, time.Now()
	return func() tea.Msg {
		t, err := forward(box, port)
		return tunnelMsg{key: key, label: label, t: t, err: err}
	}
}

// tunnelOpened records a tunnel ssh brought up; the tick notices if it ends.
func (m *Model) tunnelOpened(msg tunnelMsg) tea.Cmd {
	ts := m.tunnels[msg.key]
	if msg.err != nil {
		delete(m.tunnels, msg.key)
		return func() tea.Msg { return errMsg{fmt.Errorf("%s: %w", msg.label, msg.err)} }
	}
	if ts == nil { // closed while it opened: the TUI is leaving
		msg.t.close()
		return nil
	}
	ts.open = msg.t
	m.flash, m.flashAt = fmt.Sprintf("%s on localhost:%d (%s closes it)", msg.label, msg.t.local, m.cfg.KeyFor("service.tunnel")), time.Now()
	return nil
}

// reapTunnels drops tunnels whose ssh exited by itself, and says why.
func (m *Model) reapTunnels() {
	for key, ts := range m.tunnels {
		if ts.open == nil {
			continue
		}
		select {
		case <-ts.open.done:
		default:
			continue
		}
		delete(m.tunnels, key)
		err := ts.open.err()
		if err == nil {
			err = fmt.Errorf("tunnel on localhost:%d ended", ts.open.local)
		}
		m.flash, m.flashAt = "error: "+err.Error(), time.Now()
	}
}

// closeTunnels ends every tunnel; the TUI is leaving.
func (m *Model) closeTunnels() {
	for key, ts := range m.tunnels {
		if ts.open != nil {
			ts.open.close()
		}
		delete(m.tunnels, key)
	}
}
