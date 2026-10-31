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
	Seq        uint64                    `json:"seq"`
	Type       string                    `json:"type"` // agent.changed, agent.removed, workspace.changed, resync
	At         time.Time                 `json:"at"`
	Agent      *AgentView                `json:"agent,omitempty"`
	Workspace  *model.Workspace          `json:"workspace,omitempty"`
	Screen     *ScreenResult             `json:"screen,omitempty"`     // type "screen": a frame for the agent this connection watches
	Machine    *Machine                  `json:"machine,omitempty"`    // type "machine": the box's stats
	Containers map[string]ContainerStats `json:"containers,omitempty"` // with type "machine"
	Extras     map[string]Extras         `json:"extras,omitempty"`     // with type "machine"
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
	Target    string          `json:"target"` // the tmux target a person would attach to
	Proc      *ProcStats      `json:"proc,omitempty"`
	Git       *GitStats       `json:"git,omitempty"`
	Serving   []int           `json:"serving,omitempty"` // ports listened on by its process tree
}

// Machine is what the box itself is doing.
type Machine struct {
	OS        string        `json:"os"`
	Load1     float64       `json:"load1"`
	CPU       float64       `json:"cpu"` // percent busy over the last poll interval, all cores
	MemUsed   uint64        `json:"mem_used"`
	MemTotal  uint64        `json:"mem_total"`
	DiskUsed  uint64        `json:"disk_used"` // the filesystem holding the projects
	DiskTotal uint64        `json:"disk_total"`
	DiskRead  uint64        `json:"disk_read"`  // bytes per second over the last poll interval
	DiskWrite uint64        `json:"disk_write"` // (Linux; zero elsewhere)
	NetRx     uint64        `json:"net_rx"`     // bytes per second, all interfaces but loopback
	NetTx     uint64        `json:"net_tx"`
	Procs     int           `json:"procs"`
	Uptime    time.Duration `json:"uptime"`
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

// ContainerStats is docker stats for a workspace container.
type ContainerStats struct {
	CPU float64 `json:"cpu"`
	Mem string  `json:"mem"`
}

// State is the full picture: what "state" returns and what a client reloads
// after a resync.
type State struct {
	Host       string                    `json:"host"`
	Machine    *Machine                  `json:"machine,omitempty"`
	Containers map[string]ContainerStats `json:"containers,omitempty"` // by container name
	Extras     map[string]Extras         `json:"extras,omitempty"`
	At         time.Time                 `json:"at"`
	Seq        uint64                    `json:"seq"`
	Workspaces []model.Workspace         `json:"workspaces"`
	Agents     []AgentView               `json:"agents"`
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
}

type FocusParams struct {
	AgentRef
	Client ClientInfo `json:"client"`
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
	Action string `json:"action"` // switched, detached, last
}

type LaunchParams struct {
	Workspace string            `json:"workspace"` // id or name; default main
	Name      string            `json:"name"`
	Profile   string            `json:"profile,omitempty"`
	Dir       string            `json:"dir,omitempty"`
	Resume    bool              `json:"resume,omitempty"`
	Extra     []string          `json:"extra,omitempty"` // appended to the profile's argv
	Env       map[string]string `json:"env,omitempty"`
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

// ScreenParams asks for an agent's rendered pane. Width and Height, when
// set and nobody else is looking at the window, size the pane to fit.
type ScreenParams struct {
	AgentRef
	Width  int  `json:"width,omitempty"`
	Height int  `json:"height,omitempty"`
	Force  bool `json:"force,omitempty"` // resize even when other clients are viewing the window
}

type ScreenResult struct {
	Agent string   `json:"agent,omitempty"`
	Lines []string `json:"lines,omitempty"` // styled with SGR escapes; the whole pane, or absent on a delta
	// Delta frames carry only the rows that changed since the previous frame
	// on this stream, keyed by row number, so a keystroke's echo is one small write.
	Delta   map[int]string `json:"delta,omitempty"`
	Rows    int            `json:"rows,omitempty"` // row count the delta applies to
	CursorX int            `json:"cursor_x"`
	CursorY int            `json:"cursor_y"`
	Width   int            `json:"width"`
	Height  int            `json:"height"`
	InMode  bool           `json:"in_mode"`
	Clients int            `json:"clients"`
}

// WatchParams asks this connection for a stream of "screen" events for one
// agent, sent only when the pane changed. An empty Agent stops watching.
type WatchParams struct {
	AgentRef
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
	// Workspace instead of Agent streams the bottom Rows of every window in
	// the workspace (a board), each as its own "screen" event, at a gentler
	// rate; with Agent set as well, at a typing rate.
	Workspace string `json:"workspace,omitempty"`
	Rows      int    `json:"rows,omitempty"`
}

// KeysParams forwards keystrokes: Text is typed literally, Keys are tmux
// key names (Enter, Escape, C-c, Up) sent after it.
type KeysParams struct {
	AgentRef
	Text string   `json:"text,omitempty"`
	Keys []string `json:"keys,omitempty"`
}

// ReportParams is a lifecycle event from a hook or from `eg event`.
type ReportParams struct {
	Workspace        string    `json:"workspace,omitempty"` // default main
	Window           string    `json:"window"`
	Event            string    `json:"event"`
	State            string    `json:"state,omitempty"` // working, waiting, idle, done, failed
	NotificationType string    `json:"notification_type,omitempty"`
	SessionID        string    `json:"session_id,omitempty"`
	Message          string    `json:"message,omitempty"`
	Cwd              string    `json:"cwd,omitempty"`
	TmuxSocket       string    `json:"tmux_socket,omitempty"` // the reporting pane's server; another server's events are not ours
	At               time.Time `json:"at"`
}

type CreateWorkspaceParams struct {
	Name    string `json:"name"`
	Dir     string `json:"dir,omitempty"`
	GitURL  string `json:"git_url,omitempty"`
	Profile string `json:"profile,omitempty"`
}
