package proto

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/model"
)

func TestFramingRoundTrip(t *testing.T) {
	req := Request{V: Version, ID: "7", Method: "agent.focus", Params: json.RawMessage(`{"agent":"main/claude","client":{"tty":"/dev/ttys003"}}`)}
	line, _ := json.Marshal(req)
	var back Request
	if err := json.Unmarshal(line, &back); err != nil || back.Method != "agent.focus" || back.ID != "7" {
		t.Fatal(err, back)
	}
	var p FocusParams
	if err := json.Unmarshal(back.Params, &p); err != nil || p.Agent != "main/claude" || p.Client.TTY != "/dev/ttys003" {
		t.Fatal(err, p)
	}
	resp := Response{V: Version, ID: "7", Error: &Error{Code: ErrNotFound, Message: "no agent main/claude"}}
	line, _ = json.Marshal(resp)
	var r Response
	_ = json.Unmarshal(line, &r)
	if r.Error == nil || r.Error.Code != ErrNotFound || len(r.Result) != 0 {
		t.Fatalf("%+v", r)
	}
}

// A workspace's recipe travels in the state and in workspace.changed as the
// model carries it: components with env keys, never values.
func TestWorkspaceCarriesItsRecipe(t *testing.T) {
	w := model.Workspace{ID: "host:stack", Name: "stack", Kind: "host", Session: "stack", Running: true,
		Databases:  []string{"app"},
		Components: []model.Component{{Name: "web", Path: "web", Run: "make serve", Port: 4100, Ready: "/", Env: []string{"DATABASE_URL"}, Databases: []string{"app"}}, {Name: "lib", Path: "Lib", Source: "/src/lib"}}}
	line, _ := json.Marshal(Event{Type: "workspace.changed", Workspace: &w})
	var ev Event
	if err := json.Unmarshal(line, &ev); err != nil || ev.Workspace == nil || len(ev.Workspace.Components) != 2 {
		t.Fatal(err, ev)
	}
	if c := ev.Workspace.Components[0]; !c.IsService() || c.Port != 4100 || c.Env[0] != "DATABASE_URL" || ev.Workspace.Components[1].IsService() {
		t.Fatalf("%+v", ev.Workspace.Components)
	}
	bare, _ := json.Marshal(model.Workspace{ID: "host:plain", Name: "plain", Kind: "host", Session: "plain"})
	if strings.Contains(string(bare), "components") || strings.Contains(string(bare), "recipe_error") {
		t.Fatalf("a workspace with no recipe says nothing about one: %s", bare)
	}
}
