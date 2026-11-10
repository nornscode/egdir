package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/nornscode/egdir/internal/client"
	"github.com/nornscode/egdir/internal/config"
	"github.com/nornscode/egdir/internal/proto"
	"github.com/nornscode/egdir/internal/remote"
)

// tunnelTarget is one service port on the host to carry here.
type tunnelTarget struct {
	label string // WORKSPACE/COMPONENT, or THREAD/COMPONENT for a thread's own
	port  int    // the port on the host
}

// tunnelTargets resolves `eg tunnel REF`: WORKSPACE/COMPONENT is the
// workspace's own service of that component (or WORKSPACE/PORT, a port
// something there listens on); THREAD, or WORKSPACE/THREAD, is every
// service the thread owns. See docs/services.md.
func tunnelTargets(st proto.State, ref string) ([]tunnelTarget, error) {
	wsRef, comp, qualified := strings.Cut(ref, "/")
	if qualified {
		for i := range st.Workspaces {
			w := &st.Workspaces[i]
			if w.Name != wsRef && w.ID != wsRef {
				continue
			}
			if n, err := strconv.Atoi(comp); err == nil {
				for _, s := range st.Extras[w.ID].Services {
					if s.Port == n {
						port := s.Port
						if s.HostPort > 0 {
							port = s.HostPort // a container's port, as docker publishes it on the host
						}
						return []tunnelTarget{{label: w.Name + "/" + comp, port: port}}, nil
					}
				}
				return nil, fmt.Errorf("nothing in %s listens on %d", w.Name, n)
			}
			for _, s := range w.Services {
				if s.Component == comp && s.ThreadID == "" {
					if w.Kind == "managed" {
						return nil, fmt.Errorf("%s is a managed workspace: bin/egdir-remote tunnel %s carries its ports", w.Name, w.Name)
					}
					return []tunnelTarget{{label: w.Name + "/" + comp, port: s.Port}}, nil
				}
			}
			if !hasThread(st, w.ID, comp) {
				return nil, fmt.Errorf("%s runs no service %q; eg workspace up %s starts its services", w.Name, comp, w.Name)
			}
		}
	}
	t, err := findThread(st, ref)
	if err != nil {
		if qualified {
			return nil, fmt.Errorf("no workspace service or thread %q", ref)
		}
		return nil, err
	}
	var out []tunnelTarget
	var borrowed string
	for _, w := range st.Workspaces {
		if w.ID != t.WorkspaceID {
			continue
		}
		borrowed = w.Name
		for _, s := range w.Services {
			if s.ThreadID == t.ID {
				out = append(out, tunnelTarget{label: t.Name + "/" + s.Component, port: s.Port})
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("thread %s owns no services (eg thread serve %s starts its own); it borrows %s's: eg tunnel %s/COMPONENT", t.Name, t.Name, orDash(borrowed), orDash(borrowed))
	}
	return out, nil
}

func hasThread(st proto.State, wsID, name string) bool {
	for _, t := range st.Threads {
		if t.WorkspaceID == wsID && t.Name == name {
			return true
		}
	}
	return false
}

// cmdTunnel opens an ssh -L per target and holds them until interrupted or
// one ends. On the host itself there is nothing to carry.
func cmdTunnel(ctx context.Context, cfg config.Config, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg tunnel WORKSPACE/COMPONENT | THREAD")
	}
	st, err := c.State(ctx)
	if err != nil {
		return err
	}
	targets, err := tunnelTargets(st, args[0])
	if err != nil {
		return err
	}
	h, err := cliHost(cfg)
	if err != nil {
		return err
	}
	return holdTunnels(os.Stdout, boxOf(h), targets)
}

func holdTunnels(w io.Writer, box *remote.Target, targets []tunnelTarget) error {
	if box == nil {
		for _, t := range targets {
			fmt.Fprintf(w, "%s is on this machine: http://localhost:%d\n", t.label, t.port)
		}
		return nil
	}
	var fwds []*remote.Forward
	defer func() {
		for _, f := range fwds {
			f.Close()
		}
	}()
	for _, t := range targets {
		f, err := box.Forward(context.Background(), t.port, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", t.label, err)
		}
		fwds = append(fwds, f)
		fmt.Fprintf(w, "%s  http://localhost:%d  → %s:%d\n", t.label, f.Local, box.Host, t.port)
	}
	fmt.Fprintln(w, "open until ctrl-c")
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	ended := make(chan *remote.Forward, len(fwds))
	for _, f := range fwds {
		go func(f *remote.Forward) { <-f.Done(); ended <- f }(f)
	}
	select {
	case <-sig:
		return nil
	case f := <-ended:
		return f.Err()
	}
}

// prLines are a thread's pull requests, one per repository.
func prLines(t proto.ThreadView) []string {
	var out []string
	for _, pr := range t.PRs {
		out = append(out, pr.Component+"  "+pr.URL)
	}
	return out
}

func cmdThreadPR(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: eg thread pr THREAD")
	}
	var t proto.ThreadView
	if err := c.Call(ctx, "thread.pr", proto.ThreadPRParams{ThreadRef: proto.ThreadRef{Thread: args[0]}}, &t); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s/%s: draft pull requests, the agent's last message as each body\n", threadWorkspace(t), t.Name)
	for _, l := range prLines(t) {
		fmt.Fprintln(stdout, "  ↗ "+l)
	}
	return nil
}

// prMark is " ↗" after a thread's name once it has pull requests.
func prMark(t proto.ThreadView) string {
	if len(t.PRs) == 0 {
		return ""
	}
	return " ↗"
}
