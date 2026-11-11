package supervisor

// An agent is named for what it is (docs/desk.md): a window in a thread is
// <thread>/<profile>, a second one of the same profile <thread>/<profile>-2,
// and the thread's shell <thread>/shell. The part before the slash keeps
// names unique in the session; the part after is what the row shows under
// the thread. Threads opened before this keep their old names, <thread>,
// <thread>-2, and <thread>-sh, until they are reopened, and still resolve.

import (
	"fmt"
	"strings"

	"github.com/nornscode/egdir/internal/model"
)

// validWindowName says whether name can be a window's name: no spaces,
// ':', or '.', which tmux reads in a target, and at most one '/', between
// a thread's name and what the window is.
func validWindowName(name string) bool {
	if name == "" || strings.ContainsAny(name, " :.") {
		return false
	}
	thread, what, slashed := strings.Cut(name, "/")
	return !slashed || (thread != "" && what != "" && !strings.Contains(what, "/"))
}

// threadWindowName is a window of thread doing what: <thread>/<what>.
func threadWindowName(thread, what string) string { return thread + "/" + what }

// threadShellName is the window of a thread's shell.
func threadShellName(thread string) string { return threadWindowName(thread, "shell") }

// oldThreadShellName is the shell's name in a thread opened before
// windows were named for what they are; it is still found.
func oldThreadShellName(thread string) string { return thread + "-sh" }

// isThreadShell says whether an agent's name is the shell of thread, by
// either name.
func isThreadShell(name, thread string) bool {
	return name == threadShellName(thread) || name == oldThreadShellName(thread)
}

// agentProfile is the profile a launch runs: the one asked for, else the
// default.
func (s *Service) agentProfile(profile string) string {
	if profile == "" {
		profile = s.cfg.Defaults.Profile
	}
	if profile == "" {
		profile = "agent"
	}
	return profile
}

// freeAgentName is the name for a thread's next agent of a profile:
// <thread>/<profile> while no window holds it, else the first free
// <thread>/<profile>-N. A window of the thread that exited gives its name
// back; one of another thread never does. Call with s.mu held.
func (s *Service) freeAgentName(t *model.Thread, profile string) string {
	free := func(name string) bool {
		for _, a := range s.agents {
			if a.WorkspaceID != t.WorkspaceID || a.Name != name || a.Lifecycle == model.LifecycleGone {
				continue
			}
			if a.ThreadID != t.ID || a.Lifecycle != model.LifecycleExited {
				return false
			}
		}
		return true
	}
	base := threadWindowName(t.Name, s.agentProfile(profile))
	if free(base) {
		return base
	}
	for n := 2; ; n++ {
		if name := fmt.Sprintf("%s-%d", base, n); free(name) {
			return name
		}
	}
}
