package tui

import (
	"testing"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// After the prompt, workspace selection offers the selected thread's first.
func TestTAsksWhichWorkspace(t *testing.T) {
	popups := 0
	var offered []string
	m, f := popupModel(t, func(p *modal) {
		popups++
		switch popups {
		case 1:
			popupType(p, "sign in")
			popupPress(p, "enter")
			for _, it := range p.shown {
				offered = append(offered, it.ID)
			}
			popupType(p, "web")
			popupPress(p, "enter")
		case 2:
			popupPress(p, "enter") // model

		}
	})
	st := &m.envs[0].state
	st.Workspaces = append(st.Workspaces, model.Workspace{ID: "web", Name: "web", Kind: "host", Location: "/home/u/web", Running: true})
	m.rebuild()
	m.moveTo(indexOfThread(m, "th1"))
	press(m, "esc")
	press(m, "t")
	if len(offered) != 2 || offered[0] != "box/main" || offered[1] != "box/web" {
		t.Fatalf("offered %v, want the selected thread's workspace first and no managed one", offered)
	}
	c, ok := f.last("thread.new")
	if !ok {
		t.Fatalf("no thread.new: %v", f.methods())
	}
	if p := c.params.(proto.ThreadNewParams); p.Workspace != "web" || p.Name != "sign-in" || p.Message != "sign in" || p.Profile == "" {
		t.Fatalf("thread.new %+v", p)
	}
}
