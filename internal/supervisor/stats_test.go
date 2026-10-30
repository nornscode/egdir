package supervisor

import "testing"

func TestTreeStatsSumsTheAgentAndItsChildren(t *testing.T) {
	rows := parseProcs("  1 0 0.0 100 5000\n 20 1 1.5 2000 300\n 21 20 2.0 3000 200\n 22 21 0.5 1000 100\n 30 1 9.0 9000 10\n")
	ps := treeStats(rows, 20)
	if ps == nil || ps.Count != 3 || ps.CPU != 4.0 || ps.RSS != 6000*1024 || ps.Up.Seconds() != 300 {
		t.Fatalf("%+v", ps)
	}
	if treeStats(rows, 99) != nil {
		t.Fatal("unknown pid should be nil")
	}
}

func TestParseContainerStats(t *testing.T) {
	s := parseContainerStats("egdir-ws-demo-a-97a40e34|||0.52%|||181.3MiB / 31.2GiB\nnornsctl-dev-norns|||12.00%|||1.2GiB / 31.2GiB\n")
	if s["egdir-ws-demo-a-97a40e34"].CPU != 0.52 || s["egdir-ws-demo-a-97a40e34"].Mem != "181.3MiB" || s["nornsctl-dev-norns"].CPU != 12 {
		t.Fatalf("%+v", s)
	}
}
