package tui

import (
	"errors"
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

func TestOpenArgvPicksTheOpenerForThePlace(t *testing.T) {
	have := func(names ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			for _, h := range names {
				if h == n {
					return "/usr/bin/" + n, nil
				}
			}
			return "", errors.New("not found")
		}
	}
	cfg := config.Default()
	if argv, name, why := openArgv(cfg, true, "", "/p/x", "darwin", have()); why != "" || name != "Finder" || strings.Join(argv, " ") != "open /p/x" {
		t.Fatalf("mac: %v %q %q", argv, name, why)
	}
	if argv, _, why := openArgv(cfg, true, "", "/p/x", "linux", have("xdg-open")); why != "" || strings.Join(argv, " ") != "xdg-open /p/x" {
		t.Fatalf("linux: %v %q", argv, why)
	}
	if _, _, why := openArgv(cfg, true, "", "/p/x", "linux", have()); why == "" {
		t.Fatal("no opener should say so")
	}
	if argv, name, why := openArgv(cfg, false, "me@box", "/home/me/threads/t/egdir", "darwin", have("code")); why != "" || name != "VS Code" ||
		strings.Join(argv, " ") != "code --remote ssh-remote+me@box /home/me/threads/t/egdir" {
		t.Fatalf("remote: %v %q %q", argv, name, why)
	}
	if _, _, why := openArgv(cfg, false, "me@box", "/p", "darwin", have()); !strings.Contains(why, "me@box") {
		t.Fatalf("remote without code should name the box: %q", why)
	}
	cfg.Defaults.OpenRemote = "cyberduck sftp://{host}{dir}"
	if argv, _, why := openArgv(cfg, false, "me@box", "/p/x y", "darwin", have()); why != "" || len(argv) != 2 || argv[1] != "sftp://me@box/p/x y" {
		t.Fatalf("template keeps {dir} one argument: %v %q", argv, why)
	}
}

func TestOpenTargetFollowsTheRow(t *testing.T) {
	m, _ := testModel(proto.State{
		Workspaces: []model.Workspace{{ID: "main", Name: "main", Kind: "main", Location: "/home/me/projects"}, {ID: "ws1", Name: "demo", Kind: "managed", State: "ready"}},
		Threads:    []proto.ThreadView{{Thread: model.Thread{ID: "th1", WorkspaceID: "main", Name: "fix", Dir: "/home/me/threads/fix"}, Workspace: "main"}},
		Agents: []proto.AgentView{
			{Agent: model.Agent{ID: "a1", WorkspaceID: "main", ThreadID: "th1", Name: "fix", Dir: "/home/me/threads/fix/egdir", Lifecycle: model.LifecycleLive}, Workspace: "main"},
			{Agent: model.Agent{ID: "a2", WorkspaceID: "ws1", Name: "claude", Dir: "/workspace/app", Lifecycle: model.LifecycleLive}, Workspace: "demo"},
		},
	})
	want := map[string]string{"ws:box/main": "/home/me/projects", "thread:box/th1": "/home/me/threads/fix", "agent:a1": "/home/me/threads/fix/egdir"}
	for i, r := range m.rows {
		m.cursor = i
		dir, why := m.openTarget()
		key := rowKey(r)
		if w, ok := want[key]; ok {
			if dir != w || why != "" {
				t.Fatalf("%s: got %q %q, want %q", key, dir, why, w)
			}
		} else if key == "agent:a2" && !strings.Contains(why, "container") {
			t.Fatalf("a window inside a container cannot be opened: %q %q", dir, why)
		}
	}
}
