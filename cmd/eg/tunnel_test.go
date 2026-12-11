package main

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// serviceState is fakeState with a stack: main runs its app on 4000, the
// fix-login thread owns its own app on 4001 and api on 4002, and the
// managed workspace has a declared service and a published listener.
func serviceState() proto.State {
	st := fakeState()
	st.Workspaces[0].Services = []model.Service{
		{Component: "app", Port: 4000, Window: "app"},
		{Component: "app", ThreadID: "th_fix", Port: 4001, Window: "fix-login-app"},
		{Component: "api", ThreadID: "th_fix", Port: 4002, Window: "fix-login-api"},
	}
	st.Workspaces[1].Services = []model.Service{{Component: "web", Port: 3000}}
	st.Extras = map[string]proto.Extras{"ws1": {Services: []proto.Service{{Port: 3000, HostPort: 32778}}}, "main": {Services: []proto.Service{{Port: 8080, Proc: "python3"}}}}
	return st
}

func TestTunnelTargets(t *testing.T) {
	st := serviceState()
	for _, c := range []struct {
		ref, want, err string
	}{
		{ref: "main/app", want: "main/app:4000"},
		{ref: "fix-login", want: "fix-login/app:4001 fix-login/api:4002"},
		{ref: "main/fix-login", want: "fix-login/app:4001 fix-login/api:4002"},
		{ref: "main/8080", want: "main/8080:8080"},
		{ref: "orion-dev/3000", want: "orion-dev/3000:32778"},
		{ref: "orion-dev/web", err: "egdir-remote tunnel orion-dev"},
		{ref: "main/db", err: "runs no service \"db\""},
		{ref: "main/9999", err: "nothing in main listens on 9999"},
		{ref: "migrate", err: "owns no services"},
		{ref: "nope", err: "no thread"},
	} {
		got, err := tunnelTargets(st, c.ref)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: error %v, want %q", c.ref, err, c.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.ref, err)
			continue
		}
		var parts []string
		for _, g := range got {
			parts = append(parts, g.label+":"+strconv.Itoa(g.port))
		}
		if s := strings.Join(parts, " "); s != c.want {
			t.Errorf("%s: %s, want %s", c.ref, s, c.want)
		}
	}
}

func TestTunnelOnTheHostItselfIsJustThePort(t *testing.T) {
	var buf bytes.Buffer
	if err := holdTunnels(&buf, nil, []tunnelTarget{{label: "main/app", port: 4000}}); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "main/app is on this machine: http://localhost:4000\n" {
		t.Fatalf("%q", buf.String())
	}
}

func TestThreadsShowTheirPullRequests(t *testing.T) {
	pinNow(t)
	st := fakeState()
	st.Threads[0].PRs = []model.PR{{Component: "egdir", URL: "https://github.com/nornscode/egdir/pull/9"}, {Component: "orion", URL: "https://github.com/nornscode/orion/pull/4"}}
	var buf bytes.Buffer
	printThread(&buf, st, st.Threads[0])
	for _, want := range []string{"  pulls      ↗ egdir  https://github.com/nornscode/egdir/pull/9\n", "             ↗ orion  https://github.com/nornscode/orion/pull/4\n"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("show lacks %q:\n%s", want, buf.String())
		}
	}
	buf.Reset()
	printThreads(&buf, st.Threads, false)
	if !strings.Contains(buf.String(), "fix-login ↗") || strings.Contains(buf.String(), "migrate ↗") {
		t.Fatalf("thread ls:\n%s", buf.String())
	}
	buf.Reset()
	printRows(&buf, groupRows(hosts(st)))
	if !strings.Contains(buf.String(), "fix-login ↗") {
		t.Fatalf("ls:\n%s", buf.String())
	}
}
