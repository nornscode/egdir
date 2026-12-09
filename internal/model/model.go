// Package model is the domain: workspaces, agents, what state an agent is in,
// how much to trust that state, and which agents need a person.
//
// Two things are kept apart on purpose. Lifecycle is whether the agent's
// process is still there, which tmux can observe. Activity is what the agent
// said it was doing, which only the agent (through its hooks) can report. An
// agent can finish a turn and stay alive, so "idle" and "live" coexist.
package model

import (
	"fmt"
	"strings"
	"time"
)

// Lifecycle is what tmux shows about the agent's window.
type Lifecycle string

const (
	LifecycleUnknown Lifecycle = "unknown" // never observed, or the server was unreachable
	LifecycleLive    Lifecycle = "live"    // the window exists and a non-shell command runs in pane 0
	LifecycleShell   Lifecycle = "shell"   // pane 0 is at a shell prompt: a plain shell window, or an agent that exited to one
	LifecycleExited  Lifecycle = "exited"  // pane 0's command ended and the pane was kept (remain-on-exit)
	LifecycleGone    Lifecycle = "gone"    // the window is not there any more
)

// Activity is what the agent last reported about itself.
type Activity string

const (
	ActivityUnknown Activity = "unknown"
	ActivityWorking Activity = "working" // a turn is running
	ActivityWaiting Activity = "waiting" // asked a question or for permission
	ActivityIdle    Activity = "idle"    // ready for a prompt
	ActivityDone    Activity = "done"    // the session ended normally
	ActivityFailed  Activity = "failed"  // the process died or the agent reported an error
	// Interrupted is set by eg itself when it sends the interrupt key: Claude Code fires no
	// Stop hook after a cancelled permission prompt, so the last report would otherwise
	// keep saying "waiting". The next hook report replaces it.
	ActivityInterrupted Activity = "interrupted"
)

// Source says where an observation came from, in order of trust.
type Source string

const (
	SourceHook Source = "hook" // the agent's own lifecycle hook
	// The agent's own session file, for what its hooks did not say: a turn
	// that died on an API error where StopFailure is not installed.
	SourceTranscript Source = "transcript"
	SourceTmux       Source = "tmux" // inferred from the pane (process gone, window gone)
	SourceEg         Source = "eg"   // something eg did to the agent (interrupt, launch, reset)
	SourceNone       Source = ""
)

// Observation is one report about an agent, with its provenance.
type Observation struct {
	Activity  Activity  `json:"activity"`
	Source    Source    `json:"source"`
	At        time.Time `json:"at"`
	Event     string    `json:"event,omitempty"`      // the hook event name that produced it, if any
	Message   string    `json:"message,omitempty"`    // what the agent said, for waiting prompts
	Tool      string    `json:"tool,omitempty"`       // for a permission ask: the tool Claude wants to run
	ToolInput string    `json:"tool_input,omitempty"` // and its argument, shortened: the command, the file
}

// Thread is one piece of work inside a workspace: a worktree per component
// on one branch, an agent, and a group of windows. A window belongs to the
// thread whose directory contains its cwd. See docs/threads.md.
type Thread struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	Name        string    `json:"name"` // a tmux window name; also the branch
	Branch      string    `json:"branch"`
	Dir         string    `json:"dir"` // <threads root>/<name>; worktrees are its children
	Components  []string  `json:"components,omitempty"`
	Session     string    `json:"session,omitempty"` // the agent's last Claude session id, so the thread can be resumed after its windows are gone
	PRs         []PR      `json:"prs,omitempty"`     // pull requests thread.pr opened from the branch, one per repository; the row shows ↗
	Opened      []string  `json:"opened,omitempty"`  // pull request URLs its agents opened, from whatever branch, read from their transcripts
	CreatedAt   time.Time `json:"created_at"`
	// Settling says the work is done: the thread's windows and services
	// stop, its worktrees and branch stay to read, review, and push.
	// Archiving puts it away: the worktrees go too, and it leaves the lists.
	SettledAt  time.Time `json:"settled_at,omitempty"`
	ArchivedAt time.Time `json:"archived_at,omitempty"`

	// The review mark (docs/desk.md): per repository, the tree a person last
	// reviewed, worktree changes included; and a hold, which keeps the thread
	// in review with a note.
	Reviewed   map[string]string `json:"reviewed,omitempty"`
	ReviewedAt time.Time         `json:"reviewed_at,omitempty"`
	Held       bool              `json:"held,omitempty"`
	Note       string            `json:"note,omitempty"`

	// A planned thread (docs/desk.md) is a name, a prompt, and the
	// repositories and profile it will start with: no directory, no branch,
	// no agent until it starts.
	Planned bool   `json:"planned,omitempty"`
	Prompt  string `json:"prompt,omitempty"`
	Profile string `json:"profile,omitempty"`
}

// Open says whether the thread still has its worktrees: it is not archived.
func (t Thread) Open() bool { return t.ArchivedAt.IsZero() }

// Settled says whether the thread was settled and nothing has run in it since.
func (t Thread) Settled() bool { return t.Open() && !t.SettledAt.IsZero() }

// PR is one pull request a thread opened: its branch in one repository
// against that repository's default branch. See docs/services.md.
type PR struct {
	Component string `json:"component"`
	URL       string `json:"url"`
}

// PRFor is the thread's pull request in a component, or "" when none.
func (t Thread) PRFor(component string) string {
	for _, pr := range t.PRs {
		if pr.Component == component {
			return pr.URL
		}
	}
	return ""
}

// Workspace is a place agents live. On a host it is a folder holding a stack
// of repositories and a tmux session of the same name; a managed one is a
// container with its own tmux server. A workspace is remembered until it is
// removed, and is running while its session exists. See
// docs/hosts-and-workspaces.md.
type Workspace struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`               // "host" or "managed"
	Location  string `json:"location,omitempty"` // host: the folder; the id "main" is the one at [paths] projects
	Container string `json:"container,omitempty"`
	Session   string `json:"session"`
	State     string `json:"state,omitempty"` // for managed: ready, stopped, failed
	Running   bool   `json:"running"`         // host: the session exists

	// The recipe, when the workspace has one: egdir.json at the root of a
	// host workspace's folder, in the managed runtime's schema. Read on
	// every pass, so a hand edit shows up. See docs/services.md.
	Components  []Component `json:"components,omitempty"`
	Databases   []string    `json:"databases,omitempty"`    // the recipe's databases, in its order
	Services    []Service   `json:"services,omitempty"`     // running copies of components; filled by workspace.up (slice B)
	RecipeError string      `json:"recipe_error,omitempty"` // the one error a bad egdir.json gives, naming the key; "" when the file is valid or absent
}

// Component is one entry of a workspace's recipe: a repository, and, when
// the recipe gives it a Run command, the service that repository provides.
// Env holds the recipe's environment keys only. Values may be secrets
// filled from ~/.config/egdir/env and never leave the supervisor.
type Component struct {
	Name      string   `json:"name"`
	Path      string   `json:"path"`             // the checkout, relative to the workspace folder; the name when the recipe leaves it out
	Source    string   `json:"source,omitempty"` // where the checkout came from: a git URL, or a path linked in
	Setup     string   `json:"setup,omitempty"`
	Run       string   `json:"run,omitempty"`
	Port      int      `json:"port,omitempty"`      // the recipe's port: inside a container, or on a host a request honoured when free
	Ready     string   `json:"ready,omitempty"`     // an HTTP path that answers when the service is up
	Env       []string `json:"env,omitempty"`       // keys only, sorted
	Databases []string `json:"databases,omitempty"` // the recipe databases this component's env names through ${DB_URL_<db>}, sorted
}

// IsService says whether the component runs: a component with no run
// command is a repository and nothing more.
func (c Component) IsService() bool { return c.Run != "" }

// Service is one running copy of a component: the workspace's own, or a
// thread's when ThreadID is set. workspace.up and thread.serve
// (docs/services.md) fill these in.
type Service struct {
	Component string    `json:"component"`
	ThreadID  string    `json:"thread_id,omitempty"` // "" when the workspace runs it
	Port      int       `json:"port"`
	Window    string    `json:"window"`           // the tmux window the run command lives in, which is its log
	Ready     bool      `json:"ready"`            // the component's ready path answered on the last check
	Failed    bool      `json:"failed,omitempty"` // a thread's copy whose ready answered once and no longer does
	StartedAt time.Time `json:"started_at"`
}

// Agent is one tmux window that runs (or ran) a coding agent.
type Agent struct {
	ID              string      `json:"id"`
	WorkspaceID     string      `json:"workspace_id"`
	ThreadID        string      `json:"thread_id,omitempty"` // the thread whose directory holds this window, if any
	Name            string      `json:"name"`
	Profile         string      `json:"profile,omitempty"`
	ServerID        string      `json:"server_id,omitempty"` // tmux server pid the window id belongs to
	WindowID        string      `json:"window_id,omitempty"`
	Index           int         `json:"index,omitempty"` // the window's place in its session, for ordering
	PaneID          string      `json:"pane_id,omitempty"`
	Desk            string      `json:"desk,omitempty"` // the desk window holding the pane while it is pulled there; recomputed every poll, never stored
	Dir             string      `json:"dir,omitempty"`
	Command         string      `json:"command,omitempty"` // pane 0's current command
	Dead            bool        `json:"dead,omitempty"`    // pane 0's command exited; the pane shows its last screen
	ExternalSession string      `json:"external_session,omitempty"`
	Lifecycle       Lifecycle   `json:"lifecycle"`
	LastActivityAt  time.Time   `json:"last_activity_at"` // tmux window activity, for idle time
	Observation     Observation `json:"observation"`
	Children        Children    `json:"children"` // its subagents and background shells, as its hooks last counted them
	HeartbeatAt     time.Time   `json:"-"`        // the agent's last heartbeat; the stuck rule reads it and nothing else, and it is reread from the hook's file after a restart, never stored
	AckAt           time.Time   `json:"ack_at"`
	CreatedAt       time.Time   `json:"created_at"`
	UpdatedAt       time.Time   `json:"updated_at"`
}

// Children counts what an agent left running inside its own process
// (docs/best-in-breed.md, slice B): its subagents, the ones that failed
// this turn, and its background shells. Claude Code says them in Stop's
// background_tasks and in SubagentStart and SubagentStop; the hook does
// the arithmetic. A count, not rows.
type Children struct {
	Running int       `json:"running"` // subagents still running
	Failed  int       `json:"failed"`  // subagents whose turn died; shown in the count, never attention
	Shells  int       `json:"shells"`  // background shells, which never hold the agent working
	At      time.Time `json:"at"`      // when the count last changed
}

// String is the count as the state column says it after "working": "2
// sub", "2 sub, 1 failed", or "" when there is nothing to say.
func (c Children) String() string {
	var parts []string
	if c.Running > 0 {
		parts = append(parts, fmt.Sprintf("%d sub", c.Running))
	}
	if c.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", c.Failed))
	}
	return strings.Join(parts, ", ")
}

// Held says the agent's own turn ended with a subagent still running: its
// last word is a Stop that left it working. Nothing is expected from it
// until the child hands back, so the stale mark and the stuck clock pause.
func (a Agent) Held() bool {
	return a.Observation.Activity == ActivityWorking && a.Observation.Event == "Stop" && a.Children.Running > 0
}

// Attention is why an agent needs a person, or "" when it does not.
type Attention string

const (
	AttentionNone      Attention = ""
	AttentionWaiting   Attention = "waiting"   // a question or permission ask is open
	AttentionFailed    Attention = "failed"    // the agent died or reported failure
	AttentionCompleted Attention = "completed" // a turn ended since the last acknowledgement
	AttentionExited    Attention = "exited"    // the process left; the window shows a shell
)

// Status is the presentation of an agent at a moment: the activity to show,
// whether to trust it, and whether it needs attention.
type Status struct {
	Activity  Activity
	Stale     bool          // reported long ago and never refreshed
	Inferred  bool          // not from the agent itself
	Age       time.Duration // since the observation
	Attention Attention
}

// Describe derives Status at now. staleAfter bounds how long a "working" claim
// is believed without a fresh report; a hook that never fires (an API error,
// a crash) leaves "working" behind, and this is how that is shown honestly.
func Describe(a Agent, now time.Time, staleAfter time.Duration) Status {
	s := Status{Activity: a.Observation.Activity, Inferred: a.Observation.Source != SourceHook && a.Observation.Source != SourceTranscript}
	if s.Activity == "" {
		s.Activity = ActivityUnknown
	}
	if !a.Observation.At.IsZero() {
		s.Age = now.Sub(a.Observation.At)
	}
	switch a.Lifecycle {
	case LifecycleGone:
		s.Activity = ActivityUnknown
		s.Inferred = true
		return s
	case LifecycleExited, LifecycleShell:
		// The process is gone. A turn that was running did not finish on its own terms.
		if a.Observation.Activity == ActivityWorking || a.Observation.Activity == ActivityWaiting {
			s.Activity = ActivityFailed
			s.Inferred = true
			s.Attention = needs(a, AttentionFailed)
			return s
		}
		if a.Lifecycle == LifecycleShell {
			// A shell is a terminal. An agent that ended cleanly in it is
			// not news; a row that kept saying so was noise.
			s.Activity = ActivityUnknown
			s.Inferred = true
			return s
		}
		if !a.Observation.At.IsZero() {
			s.Attention = needs(a, AttentionExited)
		}
		return s
	}
	// A heartbeat says the turn is still going, so it holds off "working?"
	// the way an event would; the age column keeps counting from the event.
	since := s.Age
	if a.HeartbeatAt.After(a.Observation.At) {
		since = now.Sub(a.HeartbeatAt)
	}
	if s.Activity == ActivityWorking && staleAfter > 0 && since > staleAfter && !a.Held() {
		s.Stale = true
	}
	switch s.Activity {
	case ActivityWaiting:
		s.Attention = needs(a, AttentionWaiting)
	case ActivityFailed:
		s.Attention = needs(a, AttentionFailed)
	case ActivityIdle:
		if a.Observation.Event == "Stop" {
			s.Attention = needs(a, AttentionCompleted)
		}
	}
	return s
}

// Rollup is a thread's state from its agents' states: the most urgent wins.
// waiting beats failed beats working beats idle; a thread with no agents is
// unknown. Attention rolls up the same way, so the queue can list threads.
func Rollup(agents []Agent, now time.Time, staleAfter time.Duration) (Activity, Attention) {
	actRank := map[Activity]int{ActivityWaiting: 5, ActivityFailed: 4, ActivityWorking: 3, ActivityInterrupted: 2, ActivityIdle: 1, ActivityDone: 1}
	attRank := map[Attention]int{AttentionWaiting: 4, AttentionFailed: 3, AttentionCompleted: 2, AttentionExited: 1}
	act, att := ActivityUnknown, AttentionNone
	for _, a := range agents {
		st := Describe(a, now, staleAfter)
		if actRank[st.Activity] > actRank[act] {
			act = st.Activity
		}
		if attRank[st.Attention] > attRank[att] {
			att = st.Attention
		}
	}
	return act, att
}

// needs returns the attention unless the observation was acknowledged.
func needs(a Agent, kind Attention) Attention {
	if !a.AckAt.IsZero() && !a.AckAt.Before(a.Observation.At) {
		return AttentionNone
	}
	return kind
}

// Apply records an observation. Late reports (older than what is known) are
// kept as history by the caller but do not move the agent backwards.
// It returns false when the observation was not applied.
func (a *Agent) Apply(o Observation) bool {
	if o.At.IsZero() {
		return false
	}
	// What the agent says beats what was inferred, whatever the clocks say; among
	// reports of the same kind, a late one never moves the agent backwards.
	if o.Source == SourceHook && a.Observation.Source != SourceHook {
		a.Observation = o
		return true
	}
	if !a.Observation.At.IsZero() && o.At.Before(a.Observation.At) {
		return false
	}
	if o.At.Equal(a.Observation.At) && a.Observation.Source == SourceHook && o.Source != SourceHook {
		return false
	}
	a.Observation = o
	return true
}

// HeartbeatEvent is the hook event that says only that the agent is alive.
const HeartbeatEvent = "PostToolUse"

// HookActivity maps a Claude Code hook event to the activity it means. The
// egdir-notify hook already carries the result in its "state" field; this is
// the same table so events reported without it still resolve.
func HookActivity(event, notificationType string, previous Activity) Activity {
	switch event {
	case "SessionStart", "Stop":
		return ActivityIdle
	case "UserPromptSubmit":
		return ActivityWorking
	case "PermissionRequest":
		return ActivityWaiting
	case "SessionEnd":
		return ActivityDone
	case "StopFailure":
		return ActivityFailed
	case "Notification":
		switch notificationType {
		case "idle_prompt":
			return ActivityIdle
		case "permission_prompt", "elicitation_dialog", "":
			return ActivityWaiting
		}
	}
	return previous
}

// ParseActivity accepts the state words the hook writes.
func ParseActivity(s string) (Activity, error) {
	switch Activity(s) {
	case ActivityWorking, ActivityWaiting, ActivityIdle, ActivityDone, ActivityFailed, ActivityUnknown, ActivityInterrupted:
		return Activity(s), nil
	}
	return "", fmt.Errorf("unknown activity %q (want working, waiting, idle, done, failed)", s)
}

// Shells are the commands that mean "no agent runs here".
var Shells = map[string]bool{"bash": true, "zsh": true, "sh": true, "fish": true, "dash": true}

// FormatAge renders a duration the way a status column wants it.
func FormatAge(d time.Duration) string {
	switch {
	case d < 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
