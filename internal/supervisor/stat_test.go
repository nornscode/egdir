package supervisor

import (
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

func TestThreadStatScriptAndParse(t *testing.T) {
	snap := &reviewSnap{trees: map[string]repoTree{"api": {tree: "t1", base: "b1"}, "web": {tree: "same", base: "same"}}}
	script := statScript(model.Thread{Dir: "/w/threads/x"}, snap)
	if !strings.Contains(script, "/w/threads/x/api") || strings.Contains(script, "/web") {
		t.Fatalf("only the repositories that moved: %s", script)
	}
	res := parseStat("api 12 3\n\nnoise\n")
	if len(res.Repos) != 1 || res.Repos[0] != (proto.RepoStat{Name: "api", Added: 12, Removed: 3}) {
		t.Fatalf("parse: %+v", res)
	}
}
