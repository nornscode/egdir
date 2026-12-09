// Package proto is the supervisor's wire protocol: version 1, newline-delimited
// JSON over a Unix socket.
//
// A client sends Request lines and reads Response lines matched by id. After
// "events.subscribe" the server also sends Push lines, each carrying one
// Event with a sequence number. Sequence numbers increase by one; a gap, or a
// Push of type "resync", means the client missed events and should call
// "state" again. The server never blocks supervision on a slow client: a
// client whose outbound queue fills gets a resync marker instead of the
// events it missed.
package proto

import (
	"encoding/json"
	"time"

	"github.com/nornscode/egdir/internal/model"
)

const Version = 1

// Request is one call from a client.
type Request struct {
	V      int             `json:"v"`
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response answers a Request. Exactly one of Result and Error is set.
type Response struct {
	V      int             `json:"v"`
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// Push is a server-initiated line: an Event for subscribers.
type Push struct {
	V     int    `json:"v"`
	Event *Event `json:"event"`
}

// Error codes are stable strings a client can switch on.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

const (
	ErrBadRequest  = "bad_request"
	ErrNotFound    = "not_found"
	ErrUnavailable = "unavailable" // the action does not apply right now (agent gone, no client)
	ErrTmux        = "tmux"
	ErrInternal    = "internal"
)

// Event is one change the supervisor noticed.
type Event struct {
	Seq       uint64            `json:"seq"`
	Type      string            `json:"type"` // agent.changed, agent.removed, workspace.changed, workspace.removed, thread.changed, thread.removed, transcript, extras, resync
	At        time.Time         `json:"at"`
	Agent     *AgentView        `json:"agent,omitempty"`
	Workspace *model.Workspace  `json:"workspace,omitempty"` // carries the recipe too: Components, Databases, RecipeError (docs/services.md)
	Thread    *ThreadView       `json:"thread,omitempty"`
	Entries   []Entry           `json:"entries,omitempty"` // type "transcript": new lines of Agent's conversation
	Extras    map[string]Extras `json:"extras,omitempty"`  // type "extras": every workspace's servers and tunnels
}

// AgentView is an Agent plus its derived Status, so clients do not redo the
// derivation (and so every client agrees on it).
type AgentView struct {
	model.Agent
	Workspace string          `json:"workspace"` // the workspace name, for display
	Activity  model.Activity  `json:"activity"`  // derived, see model.Describe
	Stale     bool            `json:"stale"`
	Inferred  bool            `json:"inferred"`
	Age       time.Duration   `json:"age"`
	Attention model.Attention `json:"attention"`
	Ask       *Ask            `json:"ask,omitempty"` // what the agent is waiting on, while it waits
	Target    string          `json:"target"`        // the tmux target a person would attach to
	Proc      *ProcStats      `json:"proc,omitempty"`
	Git       *GitStats       `json:"git,omitempty"`
	Serving   []int           `json:"serving,omitempty"` // ports listened on by its process tree
}

// Ask is what an agent is waiting for a person to answer, as far as its
// hooks said. A permission ask names the tool and its argument, and is
// answered in place; anything else is answered in the real pane.
type Ask struct {
	Kind    string `json:"kind"` // permission, question, other
	Tool    string `json:"tool,omitempty"`
	Input   string `json:"input,omitempty"`
	Message string `json:"message,omitempty"`
}

// ThreadView is a Thread plus what its agents add up to.
type ThreadView struct {
	model.Thread
	Workspace string          `json:"workspace"` // the workspace name, for display
	Activity  model.Activity  `json:"activity"`  // see model.Rollup
	Attention model.Attention `json:"attention"`
	Agents    int             `json:"agents"`            // windows in the thread
	Children  model.Children  `json:"children"`          // its working agents' subagents, added up
	Waiting   string          `json:"waiting,omitempty"` // the waiting agent's message, if one waits
	Ask       *Ask            `json:"ask,omitempty"`     // the waiting agent's ask
	// FailedServices are the thread's own services whose ready answered and
	// no longer does; any makes the thread failed.
	FailedServices []string `json:"failed_services,omitempty"`
	// Review is derived (docs/desk.md): the agent stopped, the thread's diff
	// against main is not empty, and it moved since the review mark, or the
	// thread is held.
	Review bool `json:"review,omitempty"`
	// Opening is a thread still being made: its row is there, its worktrees
	// and first window are not yet.
	Opening bool `json:"opening,omitempty"`
}

// Entry is one line of an agent's conversation, normalized from its
// transcript: a user prompt, assistant text, a tool call on one line, a
// tool result, or an open ask.
type Entry struct {
	ID   string    `json:"id,omitempty"` // the transcript line's uuid, for dedupe
	At   time.Time `json:"at"`
	Role string    `json:"role"` // user, assistant, tool, result, ask
	Text string    `json:"text,omitempty"`
	Tool string    `json:"tool,omitempty"` // role tool: its name
	Arg  string    `json:"arg,omitempty"`  // role tool: the command, the file, shortened
	// A subagent's lines fold under the call that started it.
	Call     string `json:"call,omitempty"`     // role tool: the tool_use id
	Subagent string `json:"subagent,omitempty"` // role tool: the subagent this call starts, by type
	Side     string `json:"side,omitempty"`     // a subagent's entry: its agent id, or "-" when the line names none
	Parent   string `json:"parent,omitempty"`   // a subagent's entry: the Call that started it, when known

	// Read by the supervisor in process, never sent: a call that opens a
	// pull request, and the pull request URLs a result names.
	OpensPR bool     `json:"-"`
	PRLinks []string `json:"-"`
	// And the reason, when the entry is the one Claude Code writes as a
	// turn dies on an API error: its error value and its text.
	APIError string `json:"-"`
}

// ProcStats is an agent's process tree.
type ProcStats struct {
	PID   int           `json:"pid"`
	CPU   float64       `json:"cpu"` // percent, summed over the tree
	RSS   uint64        `json:"rss"` // bytes, summed
	Count int           `json:"count"`
	Up    time.Duration `json:"up"`
}

// GitStats is the state of the agent's checkout.
type GitStats struct {
	Branch   string `json:"branch"`
	Changed  int    `json:"changed"`            // tracked files modified
	Worktree string `json:"worktree,omitempty"` // the main checkout this directory is a linked worktree of
}

// Service is a listening TCP port in a workspace, with its process and, for
// a container, the host port docker maps it to.
type Service struct {
	Port     int    `json:"port"`
	Bind     string `json:"bind,omitempty"`
	Proc     string `json:"proc,omitempty"`
	PID      int    `json:"pid,omitempty"`
	HostPort int    `json:"host_port,omitempty"`
}

// Tunnel is a process that forwards ports: ssh -L/-R/-D, ngrok, cloudflared.
type Tunnel struct {
	PID     int    `json:"pid"`
	Command string `json:"command"`
	Ports   []int  `json:"ports,omitempty"`
	Where   string `json:"where,omitempty"` // "" for the box; "laptop" for ones the TUI found locally
}

// Extras is what a workspace runs besides agents.
type Extras struct {
	Services []Service `json:"services,omitempty"`
	Tunnels  []Tunnel  `json:"tunnels,omitempty"`
}

// State is the full picture: what "state" returns and what a client reloads
// after a resync.
type State struct {
	Host       string            `json:"host"`
	Extras     map[string]Extras `json:"extras,omitempty"`
	At         time.Time         `json:"at"`
	Seq        uint64            `json:"seq"`
	Workspaces []model.Workspace `json:"workspaces"` // each with its recipe's Components and Databases, or its RecipeError
	Threads    []ThreadView      `json:"threads,omitempty"`
	Agents     []AgentView       `json:"agents"`
}

// Methods and their parameters.

type AgentRef struct {
	Agent string `json:"agent"` // id, or workspace/name
}

type SubscribeParams struct {
	Since uint64 `json:"since"` // last seq the client saw; 0 for "from now"
}

type SubscribeResult struct {
	Seq    uint64 `json:"seq"`
	Resync bool   `json:"resync"` // since was too old; call state
}

// ClientInfo says where the person is, so focus and back can bring them home.
type ClientInfo struct {
	TTY      string `json:"tty,omitempty"`      // tmux client tty, when inside tmux
	Overview string `json:"overview,omitempty"` // the TUI's own window id, when inside tmux
	Pane     string `json:"pane,omitempty"`     // the TUI's own pane id: the desk's left pane
}

// DeskParams pulls an agent's pane onto the caller's desk, or releases it.
// Select puts the keys in the pane once it is there. See docs/desk.md.
//
// With Remote, the agent lives on a box: this machine's supervisor opens
// a pane on the desk running Remote.Argv (the ssh attach f uses), and
// release closes it again, answering with the box's viewer Session for
// the caller to release there.
type DeskParams struct {
	AgentRef
	Client ClientInfo  `json:"client"`
	Select bool        `json:"select,omitempty"`
	Remote *DeskRemote `json:"remote,omitempty"`
	// Follow says the selection moved this pane, not a person's key on it:
	// a pull acknowledges nothing, and a release spreads what stays.
	Follow bool `json:"follow,omitempty"`
	// Replace names the following pane this pull takes the place of: it goes
	// back as the new one arrives, so the stage's column keeps its shape.
	// Gone already, it is ignored.
	Replace *DeskReplace `json:"replace,omitempty"`
}

// DeskReplace is a pane on the desk: a local agent by Agent, or a box's by
// Remote's host and agent.
type DeskReplace struct {
	Agent  string      `json:"agent,omitempty"`
	Remote *DeskRemote `json:"remote,omitempty"`
}

// DeskRemote is a box agent on this machine's desk: the host, the agent's
// id there, its name, the viewer session the box handed out, and, to pull
// it, the command that attaches. Pane is where it sits, in desk.list.
type DeskRemote struct {
	Host    string   `json:"host"`
	Agent   string   `json:"agent"`
	Name    string   `json:"name,omitempty"`
	Session string   `json:"session,omitempty"`
	Argv    []string `json:"argv,omitempty"`
	Pane    string   `json:"pane,omitempty"`
}

// DeskListResult is what a desk holds from boxes.
type DeskListResult struct {
	Remote []DeskRemote `json:"remote"`
}

// DeskResult says what happened: Pulled when the pane moved this time,
// and the agent's target either way.
type DeskResult struct {
	Pulled  bool   `json:"pulled"`
	Target  string `json:"target"`
	Session string `json:"session,omitempty"` // a released box agent's viewer session
}

// DeskClearParams releases every pane on the caller's desk. The last one
// leaves the stage in its place, unless Quit says eg is leaving: then the
// stage goes too.
type DeskClearParams struct {
	Client ClientInfo `json:"client"`
	Quit   bool       `json:"quit,omitempty"`
}

// DeskStageParams asks for the stage beside eg's pane when that pane is alone
// in its window, leaving eg Width columns (0: [tmux] desk_width). The
// answer's Target is the stage's pane, "" when the window is shared.
type DeskStageParams struct {
	Client ClientInfo `json:"client"`
	Width  int        `json:"width,omitempty"`
}

// FocusParams hands the client to an agent's pane, or, with Agent empty, to
// a service's window: Window (its id) in Workspace.
type FocusParams struct {
	AgentRef
	Workspace string     `json:"workspace,omitempty"`
	Window    string     `json:"window,omitempty"`
	Client    ClientInfo `json:"client"`
	Follow    bool       `json:"follow,omitempty"` // for a desk that follows the selection: acknowledges nothing
	Bare      bool       `json:"bare,omitempty"`   // the attach is for a desk pane: no status line on the viewer
}

// FocusResult is the handoff plan. Either the supervisor already switched the
// client (Switched), or the client must run Argv in its terminal and call
// "focus.release" with Session when it returns.
type FocusResult struct {
	Switched bool     `json:"switched"`
	Argv     []string `json:"argv,omitempty"`
	Session  string   `json:"session,omitempty"`
	Target   string   `json:"target"`
}

type ReleaseParams struct {
	Session string `json:"session"`
}

type BackParams struct {
	TTY string `json:"tty"`
}

type BackResult struct {
	Action string `json:"action"` // switched, detached, last, desk
}

type LaunchParams struct {
	Workspace string            `json:"workspace"` // id or name; default main
	Name      string            `json:"name"`
	Profile   string            `json:"profile,omitempty"`
	Dir       string            `json:"dir,omitempty"`
	Resume    bool              `json:"resume,omitempty"`
	Session   string            `json:"session,omitempty"` // with Resume: the session id to resume, when the caller knows it better than the window's record
	Extra     []string          `json:"extra,omitempty"`   // appended to the profile's argv
	Env       map[string]string `json:"env,omitempty"`
	// Model is passed to the agent as --model, before Extra: one of the
	// profile's models, or any the agent takes. "" passes none.
	Model string `json:"model,omitempty"`
	// Thread launches in that thread (id, workspace/name, or name): its
	// workspace, its first worktree, and a name of its own unless one is
	// given. An agent outside a thread is only for the box's main.
	Thread string `json:"thread,omitempty"`
}

// Window operations: kill, rename, and move (swap with the window Delta
// places along in its session) the window an agent runs in.
type RenameParams struct {
	AgentRef
	Name string `json:"name"`
}

type MoveParams struct {
	AgentRef
	Delta int `json:"delta"`
}

type SendParams struct {
	AgentRef
	Text string `json:"text"`
}

type PeekParams struct {
	AgentRef
	Lines int `json:"lines"`
}

type PeekResult struct {
	Text string `json:"text"`
}

// ReportParams is a lifecycle event from a hook or from `eg event`.
type ReportParams struct {
	Workspace        string    `json:"workspace,omitempty"` // default main
	Window           string    `json:"window"`
	Thread           string    `json:"thread,omitempty"` // $EGDIR_THREAD, when the window was opened by a thread
	Event            string    `json:"event"`
	State            string    `json:"state,omitempty"` // working, waiting, idle, done, failed
	NotificationType string    `json:"notification_type,omitempty"`
	SessionID        string    `json:"session_id,omitempty"`
	Message          string    `json:"message,omitempty"`
	Tool             string    `json:"tool,omitempty"`       // PermissionRequest: tool_name
	ToolInput        string    `json:"tool_input,omitempty"` // PermissionRequest: tool_input, shortened to one line
	Cwd              string    `json:"cwd,omitempty"`
	TmuxSocket       string    `json:"tmux_socket,omitempty"` // the reporting pane's server; another server's events are not ours
	At               time.Time `json:"at"`

	// Subagents (docs/best-in-breed.md, slice B). An event with an AgentID
	// is about that child and moves its agent only to waiting. The counts
	// are the hook's, taken after this event; a report without them leaves
	// the agent's count as it was.
	AgentID         string           `json:"agent_id,omitempty"`
	AgentType       string           `json:"agent_type,omitempty"`
	OwnEvent        string           `json:"own_event,omitempty"` // with an AgentID: the agent's own last event, which State is from
	OwnAt           time.Time        `json:"own_at"`              // and its time
	Error           string           `json:"error,omitempty"`     // StopFailure: the vendor's error value
	Subagents       *int             `json:"subagents,omitempty"`
	SubagentsFailed *int             `json:"subagents_failed,omitempty"`
	Shells          *int             `json:"shells,omitempty"`
	BackgroundTasks []BackgroundTask `json:"background_tasks,omitempty"` // Stop: what the agent left running, as it said it
}

// BackgroundTask is one entry of a Stop's background_tasks: a subagent or
// a background shell still running when the agent's turn ended.
type BackgroundTask struct {
	ID          string `json:"id,omitempty"`
	Type        string `json:"type,omitempty"` // subagent or shell
	Status      string `json:"status,omitempty"`
	Description string `json:"description,omitempty"`
	AgentType   string `json:"agent_type,omitempty"`
	Command     string `json:"command,omitempty"`
}

// Workspaces. See docs/hosts-and-workspaces.md.

type WorkspaceRef struct {
	Workspace string `json:"workspace"` // id or name
}

// WorkspaceRemoved answers workspace.rm: the workspace as it was, and the
// docker volume its databases were kept in, when it had a Postgres
// container, so the CLI can name the `docker volume rm` that drops them.
type WorkspaceRemoved struct {
	model.Workspace
	Volume string `json:"volume,omitempty"`
}

// WorkspaceNewParams makes a host workspace: the folder Dir (default
// <[paths] work>/<Name>), each of Repos cloned into it (a git URL) or
// symlinked in (a path to an existing checkout), and a tmux session named
// Name opened at the folder with one shell window. No agent starts; a thread
// does that. With Adopt, every one of Repos is a checkout that exists on the
// host: a bare name is one under the host's [paths] projects, a path is
// taken as given, and nothing is cloned; one that is missing is an error
// before anything is made. That is eg workspace adopt.
type WorkspaceNewParams struct {
	Name  string   `json:"name"`
	Dir   string   `json:"dir,omitempty"`
	Repos []string `json:"repos,omitempty"`
	Adopt bool     `json:"adopt,omitempty"`
}

// Services. See docs/services.md. A component with a run command is a
// service of its workspace; workspace.up runs it in a window named after it
// and workspace.down stops it. Both return the workspace with its Services.

// WorkspaceUpParams starts services: the named Components, or every
// component with a run command when none are named.
type WorkspaceUpParams struct {
	WorkspaceRef
	Components []string `json:"components,omitempty"`
	Wait       int      `json:"wait,omitempty"` // seconds to wait for the ready checks; 0 is two minutes, negative not at all
}

// WorkspaceDownParams stops services: the named Components, or every running
// one and the workspace's Postgres when none are named.
type WorkspaceDownParams struct {
	WorkspaceRef
	Components []string `json:"components,omitempty"`
}

// WorkspaceSnapshotParams refreshes each <db>_template of the workspace's
// recipe from the live database. The workspace's own services stop for the
// seconds the copy takes and come back on the same ports.
type WorkspaceSnapshotParams struct {
	WorkspaceRef
}

// Threads. See docs/threads.md.

type ThreadRef struct {
	Thread string `json:"thread"` // id, name, or workspace/name
}

// ThreadNewParams opens a thread: worktrees on branch Name, a window group,
// and an agent, given Message as its first prompt when set.
type ThreadNewParams struct {
	Workspace  string   `json:"workspace,omitempty"`  // id or name; default main
	Name       string   `json:"name"`                 // a tmux window name; also the branch
	Projects   []string `json:"projects,omitempty"`   // host: repository names, the folder's children; required on main, where the default would be all of [paths] projects
	Components []string `json:"components,omitempty"` // managed: recipe components; host: the same as Projects. Default: every repository in the workspace
	Profile    string   `json:"profile,omitempty"`
	Model      string   `json:"model,omitempty"` // the agent's --model, when one opens now
	Message    string   `json:"message,omitempty"`
	// Later records the thread as planned instead of opening it: the name,
	// the message as its prompt, the repositories, and the profile, checked
	// now and used when thread.start opens it. See docs/desk.md.
	Later bool `json:"later,omitempty"`
}

// ThreadSettleParams stops a thread's windows and services and keeps its
// worktrees; ThreadArchiveParams removes the worktrees too.
type ThreadSettleParams struct {
	ThreadRef
}

type ThreadArchiveParams struct {
	ThreadRef
}

// ThreadStartParams opens a planned thread with what it recorded.
type ThreadStartParams struct {
	ThreadRef
}

// ThreadServeParams gives a thread its own copy of services: the named
// Components, or every service of the recipe whose repository the thread
// has a worktree of. Each runs the component's run (not setup) in the
// thread's worktree, in a window <thread>-<component>, on a port from the
// counter, with each database its env names cloned from <db>_template as
// <db>_<thread>. It returns the workspace with its Services.
type ThreadServeParams struct {
	ThreadRef
	Components []string `json:"components,omitempty"`
	Wait       int      `json:"wait,omitempty"` // seconds to wait for the ready checks; 0 is two minutes, negative not at all
}

// ThreadShellParams opens the thread's shell, <thread>/shell, in its first
// worktree with the env of the services it owns, or finds the one open.
type ThreadShellParams struct {
	ThreadRef
}

// ThreadResumeParams resumes a thread's agent: the workspace is started if
// it is stopped, and the profile's resume_session argv runs in the thread's
// agent window with the session the thread remembers (its plain resume argv
// when it remembers none).
type ThreadResumeParams struct {
	ThreadRef
}

// ThreadDiffParams asks for a thread's diff: since the review mark, or
// against main when Full or when there is no mark.
type ThreadDiffParams struct {
	ThreadRef
	Full bool `json:"full,omitempty"`
}

// ThreadStatResult is how far each repository of a thread has moved from
// main: lines added and removed, the worktree's changes included. A
// repository that has not moved is not listed.
type ThreadStatResult struct {
	Repos []RepoStat `json:"repos,omitempty"`
}

type RepoStat struct {
	Name    string `json:"name"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
}

// ThreadPRsResult is the pull request from the thread's branch in each of
// its repositories that has one, as GitHub says now (thread.prs).
type ThreadPRsResult struct {
	PRs []PRStatus `json:"prs,omitempty"`
}

// PRStatus is one pull request: its state (open, merged, closed), its
// review decision (approved, changes_requested, review_required, or ""),
// and its checks counted by how they stand.
type PRStatus struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	URL     string `json:"url"`
	Title   string `json:"title,omitempty"`
	State   string `json:"state"`
	Draft   bool   `json:"draft,omitempty"`
	Review  string `json:"review,omitempty"`
	Passed  int    `json:"passed,omitempty"`
	Failed  int    `json:"failed,omitempty"`
	Pending int    `json:"pending,omitempty"`
}

// ThreadDiffResult is the diff as text, every repository's paths prefixed
// with its name.
type ThreadDiffResult struct {
	Text string `json:"text"`
}

// DeskDiffParams opens a thread's diff in a pane on the caller's desk,
// through [defaults] pager.
type DeskDiffParams struct {
	ThreadDiffParams
	Client ClientInfo `json:"client"`
}

// ThreadCommentParams sends a review comment to the thread's agent: the
// file and line it is about, when given, and the text. It marks what the
// person saw as reviewed and ends a hold.
type ThreadCommentParams struct {
	ThreadRef
	File string `json:"file,omitempty"`
	Line int    `json:"line,omitempty"`
	Text string `json:"text"`
}

// ThreadHoldParams keeps a thread in review with a note, marking what the
// person saw as reviewed.
type ThreadHoldParams struct {
	ThreadRef
	Note string `json:"note,omitempty"`
}

// ThreadPRParams exports a thread as pull requests: in each repository whose
// worktree has commits the default branch lacks, the thread's branch is
// pushed and one draft pull request opened with gh against that default
// branch, titled after the thread, with the agent's last message as the
// body for the person to edit (the thread name when there is none). The
// result is the thread with its PRs filled in. See docs/services.md.
type ThreadPRParams struct {
	ThreadRef
}

// TranscriptParams asks for the last Limit entries of an agent's conversation.
type TranscriptParams struct {
	AgentRef
	Limit int `json:"limit,omitempty"` // default 200
}

type TranscriptResult struct {
	Entries  []Entry `json:"entries"`
	Complete bool    `json:"complete"` // true when Entries is the whole conversation, not a tail
}
