package tui

import (
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

func TestUnderThread(t *testing.T) {
	for _, c := range []struct{ name, thread, want string }{
		{"desk-K/claude", "desk-K", "claude"},
		{"desk-K/claude-2", "desk-K", "claude 2"},
		{"desk-K/codex", "desk-K", "codex"},
		{"desk-K/shell", "desk-K", "shell"},
		{"desk-K/shell-12", "desk-K", "shell 12"},
		{"desk-K/my-agent", "desk-K", "my-agent"},
	} {
		if got, ok := underThread(c.name, c.thread); !ok || got != c.want {
			t.Errorf("underThread(%q, %q) = %q %v, want %q", c.name, c.thread, got, ok, c.want)
		}
	}
	// Names from before, and another thread's, are not under this one.
	for _, c := range []struct{ name, thread string }{{"desk-K", "desk-K"}, {"desk-K-sh", "desk-K"}, {"desk-K-2", "desk-K"}, {"desk/claude", "desk-K"}, {"x/claude", ""}} {
		if got, ok := underThread(c.name, c.thread); ok {
			t.Errorf("underThread(%q, %q) = %q, want none", c.name, c.thread, got)
		}
	}
}

// A thread's windows read as what they are under it: claude, claude 2,
// codex, shell; a thread opened before keeps its windows' full names.
func TestThreadRowsReadAsWhatTheyAre(t *testing.T) {
	st := mixedState()
	st.Threads = append(st.Threads, proto.ThreadView{
		Thread:    model.Thread{ID: "th2", WorkspaceID: "main", Name: "desk-K", Branch: "desk-K", Dir: "/home/u/threads/desk-K"},
		Workspace: "main", Activity: model.ActivityWorking, Agents: 4,
	})
	for i, name := range []string{"desk-K/claude", "desk-K/claude-2", "desk-K/codex", "desk-K/shell"} {
		a := proto.AgentView{Agent: model.Agent{ID: "k" + string(rune('0'+i)), WorkspaceID: "main", ThreadID: "th2", Name: name, Profile: strings.TrimSuffix(name[len("desk-K/"):], "-2"), Lifecycle: model.LifecycleLive, Index: 10 + i}, Workspace: "main", Activity: model.ActivityIdle}
		if strings.HasSuffix(name, "/shell") {
			a.Profile, a.Lifecycle, a.Command = "", model.LifecycleShell, "zsh"
		}
		st.Agents = append(st.Agents, a)
	}
	m, _ := testModel(st)
	press(m, "esc")
	v := strings.Join(view(m), "\n")
	for _, row := range []string{"○ claude ", "○ claude 2 ", "○ codex ", "$ shell "} {
		if !strings.Contains(v, row) {
			t.Fatalf("no row %q:\n%s", row, v)
		}
	}
	if strings.Contains(v, "desk-K/") {
		t.Fatalf("a row repeats its thread's name:\n%s", v)
	}
	// fix-login was opened before: its agent and shell keep their names.
	if !strings.Contains(v, "fix-login-sh") || strings.Count(v, "fix-login") < 3 {
		t.Fatalf("an old thread's windows:\n%s", v)
	}
}
