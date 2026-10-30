package proto

import (
	"encoding/json"
	"testing"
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
