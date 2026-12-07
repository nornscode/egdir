package tui

import (
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/client"
	"github.com/nornscode/egdir/internal/proto"
)

// An off host is not dialed and raises no warning; turning it on dials it,
// turning it off again drops it, and each choice is remembered.
func TestHostOff(t *testing.T) {
	m, _ := testModel(proto.State{})
	calls := 0
	box := &env{Host: Host{Name: "box", Off: true, Redial: func() (*client.Client, error) {
		calls++
		return nil, errors.New("ssh: no route to host")
	}}, idx: 1}
	m.envs = append(m.envs, box)
	saved := map[string]bool{}
	m.saveHostOff = func(name string, off bool) error { saved[name] = off; return nil }

	m.Update(redialNow{env: 1})
	if calls != 0 {
		t.Fatal("an off host was dialed")
	}
	if len(m.warnings()) != 0 || strings.Contains(ansi.Strip(m.viewFooter()), "warning") {
		t.Fatal("an off host should not warn")
	}
	if got := ansi.Strip(strings.Join(m.messageLines(80), "\n")); !strings.Contains(got, "box is off") {
		t.Fatalf("the messages should say the host is off: %q", got)
	}

	cmd := m.setHostOff(box, false)
	if box.Off || saved["box"] || cmd == nil {
		t.Fatalf("box should be on and dialing: off %v saved %v", box.Off, saved)
	}
	if _, ok := cmd().(redialNow); !ok {
		t.Fatal("turning a host on should dial it")
	}

	box.Err = "unreachable"
	m.setHostOff(box, true)
	if !box.Off || !saved["box"] || box.Err != "" || len(m.warnings()) != 0 {
		t.Fatalf("box should be off and quiet: %+v", box.Host)
	}
	// What the dial already under way says is dropped.
	m.Update(redialed{env: 1, err: errors.New("late")})
	if box.Err != "" {
		t.Fatalf("a late dial result reached an off host: %q", box.Err)
	}
}
