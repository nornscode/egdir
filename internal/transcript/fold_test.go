package transcript

import (
	"testing"

	"github.com/nornscode/egdir/internal/proto"
)

// Subagent lines fold under their call; ones whose call is not held, or
// that name none, still fold, at their own place.
func TestFold(t *testing.T) {
	f := Fold([]proto.Entry{
		{ID: "s1", Role: "assistant", Text: "early", Side: "a9", Parent: "toolu_gone"},
		{ID: "u1", Role: "user", Text: "hi"},
		{ID: "t1", Role: "tool", Tool: "Task", Call: "toolu_b", Subagent: "Explore"},
		{ID: "s2", Role: "assistant", Text: "inline", Side: "-"},
		{ID: "s3", Role: "tool", Tool: "Grep", Side: "a1", Parent: "toolu_b"},
	})
	if len(f.Main) != 3 || f.Main[0].Role != RoleFold || f.Main[0].Call != "toolu_gone" || f.Names["toolu_gone"] != "subagent" {
		t.Fatalf("main: %+v", f.Main)
	}
	if len(f.Groups["toolu_gone"]) != 1 || len(f.Groups["toolu_b"]) != 2 || f.Groups["toolu_b"][0].Side != "" || f.Names["toolu_b"] != "Explore" {
		t.Fatalf("groups: %+v names %+v", f.Groups, f.Names)
	}
}
