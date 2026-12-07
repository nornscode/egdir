package tui

import (
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

func TestPromptThreadNames(t *testing.T) {
	for _, tc := range []struct{ prompt, want string }{
		{"Please fix the API", "fix-api"},
		{"Can you help me fix the login bug?", "fix-login-bug"},
		{"sign in", "sign-in"},
		{"!!!", "thread"},
		{strings.Repeat("x", 1000), strings.Repeat("x", 20)},
	} {
		if got := deriveName(tc.prompt); got != tc.want {
			t.Errorf("deriveName(%q) = %q, want %q", tc.prompt, got, tc.want)
		}
	}
	m, _ := testModel(proto.State{Threads: []proto.ThreadView{
		{Thread: model.Thread{Name: "fix-api"}},
		{Thread: model.Thread{Name: "fix-api-2"}},
	}})
	if got := m.threadName(m.envs[0], "please fix the API"); got != "fix-api-3" {
		t.Fatalf("duplicate name: %s", got)
	}
}

func TestThreadModelChoiceUsesItsProfile(t *testing.T) {
	m, f := testModel(makingState())
	// Include a profile whose agent uses its own default model.
	profile := m.cfg.Profiles["codex"]
	profile.Models = nil
	m.cfg.Profiles["codex"] = profile
	run(m, m.newThreadIn(m.envs[0], "host:norns", "fix the API"))
	found := false
	for i, a := range m.palette {
		if a.ID == "codex/" {
			m.paletteIdx = i
			found = true
			break
		}
	}
	if !found {
		t.Fatal("profile without configured models missing from model picker")
	}
	press(m, "enter")
	c, ok := f.last("thread.new")
	if !ok {
		t.Fatal("no thread created")
	}
	p := c.params.(proto.ThreadNewParams)
	if p.Profile != "codex" || p.Model != "" || p.Message != "fix the API" {
		t.Fatalf("wrong model choice: %+v", p)
	}
}
