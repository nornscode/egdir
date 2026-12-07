// Package config loads ~/.config/egdir/eg.toml: paths, keys, launch profiles.
// Missing file means defaults. Every error names the key and what would fix it.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type Config struct {
	Paths      Paths               `toml:"paths"`
	Supervisor Supervisor          `toml:"supervisor"`
	Tmux       Tmux                `toml:"tmux"`
	Hosts      map[string]Host     `toml:"hosts"`
	Keys       map[string][]string `toml:"keys"`
	Profiles   map[string]Profile  `toml:"profiles"`
	Defaults   Defaults            `toml:"defaults"`
	Ports      Ports               `toml:"ports"`

	// Spellings from before 2026-10-31, read into Hosts with a warning.
	Remote       Remote                 `toml:"remote"`
	Environments map[string]Environment `toml:"environments"`

	// Warnings is what Load found that still works but should change: a
	// legacy table, a renamed key. The CLI prints them once to stderr.
	Warnings []string `toml:"-"`
}

type Paths struct {
	Socket     string `toml:"socket"`
	Database   string `toml:"database"`
	Events     string `toml:"events"`     // where egdir-notify writes <window>.json
	Workspaces string `toml:"workspaces"` // the managed runtime's records
	Projects   string `toml:"projects"`   // ~/projects: the folder of the "main" workspace
	Work       string `toml:"work"`       // ~/work: where workspace.new makes a folder per workspace
	Threads    string `toml:"threads"`    // ~/threads: the main workspace's thread directories; other workspaces keep theirs in <folder>/threads
	Log        string `toml:"log"`
}

type Supervisor struct {
	Poll            Duration `toml:"poll"`              // how often tmux is read
	StaleAfter      Duration `toml:"stale_after"`       // a working claim older than this is shown as stale
	StuckAfter      Duration `toml:"stuck_after"`       // working with no hook event this long is failed ("no event for 20m"); 0 never
	Containers      Duration `toml:"containers"`        // how often managed containers are read (slower: docker exec)
	ForgetGoneAfter Duration `toml:"forget_gone_after"` // drop the record of a window gone this long; 0 keeps forever
	IdleExit        Duration `toml:"idle_exit"`         // an on-demand daemon exits after this long with no client; 0 never
}

type Tmux struct {
	MainSession string `toml:"main_session"`
	SocketName  string `toml:"socket_name"` // -L; empty for the default server
	ReturnKey   string `toml:"return_key"`  // documentation of the prefix binding that runs `eg back`
	Style       *bool  `toml:"style"`       // on a server of eg's own: hide the status line and bind the return key (default true)
	DeskWidth   int    `toml:"desk_width"`  // columns eg keeps beside the stage on its desk (default 48)
	Sidebar     string `toml:"sidebar"`     // ignored: the list is by state; read so a config that sets it still loads
}

// Styled says whether eg sets up its own tmux server's look and keys.
func (t Tmux) Styled() bool { return t.SocketName != "" && (t.Style == nil || *t.Style) }

// Host is one machine agents run on: this one (no ssh) or a box reached
// over ssh. Each has its own supervisor and runs its own workspaces; the
// TUI shows them all. See docs/hosts-and-workspaces.md.
type Host struct {
	SSH     string `toml:"ssh"`     // user@host or an ssh config Host; empty means this machine
	Session string `toml:"session"` // the tmux session that keeps the workspace id "main" there (this machine only; default [tmux] main_session)
}

// Remote is the pre-hosts way to name one box. Read into Hosts as "box".
type Remote struct {
	Host string `toml:"host"`
}

// Environment is the pre-2026-10-31 spelling of Host. Read into Hosts.
type Environment struct {
	Host    string `toml:"host"`
	Session string `toml:"session"`
}

type Profile struct {
	Command       []string          `toml:"command"`        // argv; no shell interpretation
	Resume        []string          `toml:"resume"`         // argv to continue the last session in dir
	ResumeSession []string          `toml:"resume_session"` // argv to resume a known session id; {session} is replaced
	Interrupt     []string          `toml:"interrupt"`      // tmux key names to send
	Env           map[string]string `toml:"env"`
	Shell         bool              `toml:"shell"` // when true, Command is one string run by the shell
	// Models are the models the launcher offers for this profile, passed to
	// the agent as --model; the first is the default. Empty asks nothing
	// and passes nothing, as a config from before models did.
	Models []string `toml:"models"`
}

// DefaultModel is the profile's first model, "" when it names none.
func (p Profile) DefaultModel() string {
	if len(p.Models) == 0 {
		return ""
	}
	return p.Models[0]
}

type Defaults struct {
	Profile    string `toml:"profile"`
	Host       string `toml:"host"`        // the host CLI commands talk to when $EG_HOST is unset; default this machine
	Open       string `toml:"open"`        // command that opens a local directory; {dir} is replaced (default: the OS opener)
	OpenRemote string `toml:"open_remote"` // command that opens a directory on a box; {host} and {dir} are replaced (default: VS Code over ssh)
	Postgres   string `toml:"postgres"`    // a postgres:// URL a workspace without Docker creates its databases on; empty means run a container
	Pager      string `toml:"pager"`       // reads a thread's diff on stdin in its desk pane; empty means delta when installed, else less -R
}

// Ports is where workspace and thread services listen. One counter per
// host hands out ports from Base upward; a recipe's own port is a request
// honoured when free. See docs/services.md.
type Ports struct {
	Base int `toml:"base"`
}

// Duration parses "2s", "10m" in TOML.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return fmt.Errorf("%q is not a duration such as 2s or 10m", string(b))
	}
	d.Duration = v
	return nil
}

// Actions every key binding must name. The TUI and palette dispatch on these.
var Actions = []string{
	"nav.down", "nav.up", "nav.top", "nav.bottom", "nav.page_down", "nav.page_up",
	"agent.enter", "agent.focus", "agent.last", "agent.next_attention", "agent.interrupt", "agent.ack",
	"desk.pull", "desk.release", "desk.clear",
	"shell.new", "agent.resume", "workspace.new", "workspace.start", "workspace.stop", "workspace.rm", "thread.new", "thread.launch", "thread.resume", "thread.shell", "thread.settle", "thread.archive", "thread.pr",
	"service.tunnel",
	"thread.review", "thread.diff", "thread.comment", "thread.hold",
	"window.close", "window.rename", "window.move_up", "window.move_down",
	"view.filter", "view.column", "view.panel", "view.drawer", "panel.enter", "panel.leave", "view.attention", "view.messages", "view.refresh",
	"palette.open", "help.toggle", "app.quit", "host.toggle", "host.power", "open.dir",
}

func DefaultKeys() map[string][]string {
	return map[string][]string{
		// Few keys: Enter goes into a pane (Esc there interrupts an agent),
		// the desk follows the cursor, and the rest is in the palette.
		"nav.down": {"j", "down"}, "nav.up": {"k", "up"}, "nav.top": {"g g", "home"}, "nav.bottom": {"G", "end"},
		"nav.page_down": {"ctrl+d", "pgdown"}, "nav.page_up": {"ctrl+u", "pgup"},
		"agent.enter": {"enter"}, "agent.focus": {}, "agent.last": {}, "agent.next_attention": {"n"},
		"agent.interrupt": {}, "agent.ack": {}, "desk.pull": {}, "desk.release": {},
		"thread.review": {"r"}, "thread.diff": {"d"}, "thread.comment": {}, "thread.hold": {}, "thread.settle": {"x"}, "thread.archive": {},
		"shell.new": {}, "agent.resume": {}, "workspace.new": {}, "thread.new": {"t"}, "thread.launch": {},
		"window.close": {}, "thread.shell": {"s"}, "window.rename": {}, "window.move_up": {}, "window.move_down": {},
		"view.filter": {"/"}, "view.column": {}, "view.panel": {"|"}, "view.drawer": {"_"}, "panel.enter": {"l", "right"}, "panel.leave": {"h", "left"}, "view.attention": {}, "view.messages": {"!", "m"}, "view.refresh": {},
		"palette.open": {"ctrl+p", ":"}, "help.toggle": {"?"}, "app.quit": {"q", "ctrl+c"}, "host.toggle": {"tab", "z"}, "host.power": {}, "open.dir": {},
		"service.tunnel": {},
	}
}

// SharedKeys are actions that may share a key because they apply to
// different rows: t is the thread on a workspace and the tunnel on a
// service. The key runs the first of them that is for the selected row.
var SharedKeys = [][]string{{"service.tunnel", "thread.new"}}

func shareable(a, b string) bool {
	for _, set := range SharedKeys {
		if slices.Contains(set, a) && slices.Contains(set, b) {
			return true
		}
	}
	return false
}

func Default() Config {
	home, _ := os.UserHomeDir()
	state := filepath.Join(home, ".local/state/egdir")
	return Config{
		Paths: Paths{
			Socket: filepath.Join(state, "eg.sock"), Database: filepath.Join(state, "eg.db"),
			Events: filepath.Join(state, "events"), Workspaces: filepath.Join(state, "workspaces"),
			Projects: filepath.Join(home, "projects"), Work: filepath.Join(home, "work"), Threads: filepath.Join(home, "threads"), Log: filepath.Join(state, "eg.log"),
		},
		Supervisor: Supervisor{Poll: Duration{2 * time.Second}, StaleAfter: Duration{10 * time.Minute}, StuckAfter: Duration{20 * time.Minute}, Containers: Duration{6 * time.Second}, ForgetGoneAfter: Duration{7 * 24 * time.Hour}, IdleExit: Duration{15 * time.Minute}},
		Tmux:       Tmux{MainSession: "main", ReturnKey: "g", DeskWidth: 48},
		Keys:       DefaultKeys(),
		Hosts:      map[string]Host{},
		Profiles: map[string]Profile{
			"claude": {Command: []string{"claude"}, Resume: []string{"claude", "--continue"}, ResumeSession: []string{"claude", "--resume", "{session}"}, Interrupt: []string{"Escape"},
				Models: []string{"claude-opus-5-5", "claude-fable-5-2", "claude-sonnet-5-5", "claude-haiku-5-5"}},
			// --no-daemon: Codex otherwise runs turns, and its hooks, in a shared
			// background server with the environment of whichever pane started it,
			// so egdir-notify could not tell which window a hook is for.
			"codex": {Command: []string{"codex", "--no-daemon"}, Resume: []string{"codex", "resume", "--last", "--no-daemon"}, Interrupt: []string{"Escape"}},
			"shell": {Command: []string{}, Interrupt: []string{"C-c"}},
		},
		Defaults: Defaults{Profile: "claude"},
		Ports:    Ports{Base: 4000},
	}
}

// Path is where the config lives: $EG_CONFIG or ~/.config/egdir/eg.toml.
func Path() string {
	if p := os.Getenv("EG_CONFIG"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config/egdir/eg.toml")
}

// Load reads Path() over the defaults. A missing file is fine.
func Load() (Config, error) {
	return LoadFile(Path())
}

func LoadFile(path string) (Config, error) {
	return loadFile(path)
}

func loadFile(path string) (Config, error) {
	cfg := Default()
	// Keys from the file replace the default binding for that action only.
	userKeys := map[string][]string{}
	fileCfg := Config{Keys: userKeys}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, cfg.Validate()
	}
	if err != nil {
		return cfg, err
	}
	meta, err := toml.Decode(string(data), &fileCfg)
	if err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		names := make([]string, len(undecoded))
		for i, k := range undecoded {
			names[i] = k.String()
		}
		return cfg, fmt.Errorf("%s: unknown key(s) %s; see examples/eg.toml for the keys that exist", path, strings.Join(names, ", "))
	}
	// Closing a thread became settling it, 2026-11-18.
	renamed := false
	if keys, ok := userKeys["thread.close"]; ok {
		delete(userKeys, "thread.close")
		if _, both := userKeys["thread.settle"]; !both {
			userKeys["thread.settle"] = keys
		}
		renamed = true
	}
	// Merge: scalars that were set win; maps merge per entry.
	merge(&cfg, fileCfg, meta)
	cfg.Warnings = legacy(&cfg, fileCfg, meta)
	if renamed {
		cfg.Warnings = append(cfg.Warnings, `[keys] "thread.close" is now "thread.settle"; rename it in `+path)
	}
	return cfg, cfg.Validate()
}

// legacy reads the tables and keys from before the host rename into their
// new places and says so, one line each, so a config keeps working while
// its owner updates it.
func legacy(cfg *Config, f Config, meta toml.MetaData) []string {
	var warns []string
	if len(f.Environments) > 0 {
		if len(f.Hosts) > 0 {
			warns = append(warns, "[environments] is ignored because [hosts] is set; remove it")
		} else {
			for name, e := range f.Environments {
				cfg.Hosts[name] = Host{SSH: e.Host, Session: e.Session}
			}
			warns = append(warns, "[environments.NAME] is now [hosts.NAME], and its host = is now ssh =; rename them in "+Path())
		}
	}
	if meta.IsDefined("remote", "host") && f.Remote.Host != "" {
		if len(cfg.Hosts) > 0 {
			warns = append(warns, "[remote] host is ignored because hosts are configured; remove it")
		} else {
			cfg.Hosts["box"] = Host{SSH: f.Remote.Host}
			warns = append(warns, `[remote] host is now [hosts.box] ssh = "..."; rename it in `+Path())
		}
	}
	for old, now := range map[string]string{"env.toggle": "host.toggle", "workspace.create": "workspace.new"} {
		if keys, ok := f.Keys[old]; ok {
			cfg.Keys[now] = keys
			delete(cfg.Keys, old)
			warns = append(warns, "[keys] "+old+" is now "+now)
		}
	}
	// c is a shell now, and s with it; agents come from threads, and eg
	// launch stays in the CLI.
	var shellKeys []string
	for _, old := range []string{"agent.launch", "window.shell"} {
		if keys, ok := f.Keys[old]; ok {
			shellKeys = append(shellKeys, keys...)
			delete(cfg.Keys, old)
			warns = append(warns, "[keys] "+old+" is now shell.new, a shell named shell asking nothing; agents start from a thread")
		}
	}
	if shellKeys != nil {
		cfg.Keys["shell.new"] = shellKeys
	}
	// eg has no prompt line, one list, and a drawer that is only the shell.
	for old, why := range map[string]string{
		"prompt.focus":    "is gone with the prompt line; remove it (the palette and the launcher make things)",
		"view.sidebar":    "is gone: the list by state is the only list; remove it",
		"view.drawer_tab": "is gone: the drawer is the shell alone; remove it",
	} {
		if _, ok := f.Keys[old]; ok {
			delete(cfg.Keys, old)
			warns = append(warns, "[keys] "+old+" "+why)
		}
	}
	// The conversation panel left the TUI (docs/desk.md): eg's pane is the
	// list alone, so nothing scrolls a panel or sizes the list against one.
	for _, old := range []string{"panel.focus", "list.focus", "view.list_narrower", "view.list_wider", "view.gone"} {
		if _, ok := f.Keys[old]; ok {
			delete(cfg.Keys, old)
			why := "is gone with the conversation panel; remove it (eg log prints a conversation)"
			if old == "view.gone" {
				why = "is gone: the list never shows gone windows; eg ls -a lists them, eg forget drops them"
			}
			warns = append(warns, "[keys] "+old+" "+why)
		}
	}
	return warns
}

func merge(cfg *Config, f Config, meta toml.MetaData) {
	set := func(key ...string) bool { return meta.IsDefined(key...) }
	if set("paths", "socket") {
		cfg.Paths.Socket = f.Paths.Socket
	}
	if set("paths", "database") {
		cfg.Paths.Database = f.Paths.Database
	}
	if set("paths", "events") {
		cfg.Paths.Events = f.Paths.Events
	}
	if set("paths", "workspaces") {
		cfg.Paths.Workspaces = f.Paths.Workspaces
	}
	if set("paths", "projects") {
		cfg.Paths.Projects = f.Paths.Projects
	}
	if set("paths", "work") {
		cfg.Paths.Work = f.Paths.Work
	}
	if set("paths", "threads") {
		cfg.Paths.Threads = f.Paths.Threads
	}
	if set("paths", "log") {
		cfg.Paths.Log = f.Paths.Log
	}
	if set("supervisor", "poll") {
		cfg.Supervisor.Poll = f.Supervisor.Poll
	}
	if set("supervisor", "stale_after") {
		cfg.Supervisor.StaleAfter = f.Supervisor.StaleAfter
	}
	if set("supervisor", "stuck_after") {
		cfg.Supervisor.StuckAfter = f.Supervisor.StuckAfter
	}
	if set("supervisor", "containers") {
		cfg.Supervisor.Containers = f.Supervisor.Containers
	}
	if set("supervisor", "forget_gone_after") {
		cfg.Supervisor.ForgetGoneAfter = f.Supervisor.ForgetGoneAfter
	}
	if set("supervisor", "idle_exit") {
		cfg.Supervisor.IdleExit = f.Supervisor.IdleExit
	}
	if set("tmux", "main_session") {
		cfg.Tmux.MainSession = f.Tmux.MainSession
	}
	if set("tmux", "socket_name") {
		cfg.Tmux.SocketName = f.Tmux.SocketName
	}
	if set("tmux", "return_key") {
		cfg.Tmux.ReturnKey = f.Tmux.ReturnKey
	}
	if set("tmux", "style") {
		cfg.Tmux.Style = f.Tmux.Style
	}
	if set("tmux", "desk_width") {
		cfg.Tmux.DeskWidth = f.Tmux.DeskWidth
	}
	if set("defaults", "profile") {
		cfg.Defaults.Profile = f.Defaults.Profile
	}
	if set("defaults", "open") {
		cfg.Defaults.Open = f.Defaults.Open
	}
	if set("defaults", "open_remote") {
		cfg.Defaults.OpenRemote = f.Defaults.OpenRemote
	}
	if set("defaults", "host") {
		cfg.Defaults.Host = f.Defaults.Host
	}
	if set("defaults", "postgres") {
		cfg.Defaults.Postgres = f.Defaults.Postgres
	}
	if set("ports", "base") {
		cfg.Ports.Base = f.Ports.Base
	}
	for name, h := range f.Hosts {
		cfg.Hosts[name] = h
	}
	for action, keys := range f.Keys {
		cfg.Keys[action] = keys
		// A key the file gives to this action is taken away from the defaults of every other.
		for other, defaults := range cfg.Keys {
			if other == action {
				continue
			}
			if _, fromFile := f.Keys[other]; fromFile {
				continue
			}
			kept := defaults[:0:0]
			for _, k := range defaults {
				if !contains(keys, k) {
					kept = append(kept, k)
				}
			}
			cfg.Keys[other] = kept
		}
	}
	for name, p := range f.Profiles {
		cfg.Profiles[name] = p
	}
	home, _ := os.UserHomeDir()
	for _, p := range []*string{&cfg.Paths.Socket, &cfg.Paths.Database, &cfg.Paths.Events, &cfg.Paths.Workspaces, &cfg.Paths.Projects, &cfg.Paths.Work, &cfg.Paths.Threads, &cfg.Paths.Log} {
		if strings.HasPrefix(*p, "~/") {
			*p = filepath.Join(home, (*p)[2:])
		}
	}
}

// Validate checks the parts a typo would break, with the fix in the message.
func (c Config) Validate() error {
	known := map[string]bool{}
	for _, a := range Actions {
		known[a] = true
	}
	seen := map[string]string{}
	actions := make([]string, 0, len(c.Keys))
	for a := range c.Keys {
		actions = append(actions, a)
	}
	sort.Strings(actions)
	for _, action := range actions {
		if !known[action] {
			return fmt.Errorf("[keys] %s: no such action; actions are %s", action, strings.Join(Actions, ", "))
		}
		for _, k := range c.Keys[action] {
			if k == "" {
				return fmt.Errorf("[keys] %s: empty key", action)
			}
			if other, dup := seen[k]; dup && other != action && !shareable(other, action) {
				return fmt.Errorf("[keys] %q is bound to both %s and %s; give one of them another key", k, other, action)
			}
			seen[k] = action
		}
	}
	if _, ok := c.Profiles[c.Defaults.Profile]; !ok {
		return fmt.Errorf("[defaults] profile = %q is not in [profiles]; define [profiles.%s] or pick one of %s",
			c.Defaults.Profile, c.Defaults.Profile, strings.Join(c.ProfileNames(), ", "))
	}
	for name, p := range c.Profiles {
		if len(p.Models) > 0 && len(p.Command) == 0 {
			return fmt.Errorf("[profiles.%s] models needs a command to pass --model to", name)
		}
		for _, m := range p.Models {
			if strings.TrimSpace(m) == "" || strings.ContainsAny(m, " \t") {
				return fmt.Errorf("[profiles.%s] models: %q is not a model name", name, m)
			}
		}
		if p.Shell && len(p.Command) != 1 {
			return fmt.Errorf("[profiles.%s] shell = true needs command = [\"one shell string\"]", name)
		}
		if strings.ContainsAny(name, " /:") {
			return fmt.Errorf("[profiles.%s]: profile names cannot contain spaces, '/' or ':'", name)
		}
	}
	if c.Supervisor.Poll.Duration < 200*time.Millisecond {
		return fmt.Errorf("[supervisor] poll = %s is too fast; 1s or more", c.Supervisor.Poll)
	}
	if c.Tmux.MainSession == "" {
		return errors.New("[tmux] main_session cannot be empty")
	}
	for name := range c.Hosts {
		if strings.ContainsAny(name, " /:@") || name == "" {
			return fmt.Errorf("[hosts.%s]: names cannot be empty or contain spaces, '/', ':' or '@'", name)
		}
	}
	if h := c.Defaults.Host; h != "" && !strings.Contains(h, "@") {
		if _, ok := c.Hosts[h]; !ok && !(h == "local" && len(c.Hosts) == 0) {
			return fmt.Errorf("[defaults] host = %q names no [hosts.%s] table", h, h)
		}
	}
	if b := c.Ports.Base; b < 1024 || b > 65535 {
		return fmt.Errorf("[ports] base = %d must be between 1024 and 65535; services take ports from there upward", b)
	}
	if pg := c.Defaults.Postgres; pg != "" && !strings.HasPrefix(pg, "postgres://") && !strings.HasPrefix(pg, "postgresql://") {
		return fmt.Errorf("[defaults] postgres = %q must be a postgres:// URL, such as postgres://user:pass@localhost:5432", pg)
	}
	return nil
}

// HostList lists the hosts to show, this machine first then by name. With
// no [hosts] table there is one host, this machine, named "local".
func (c Config) HostList() []NamedHost {
	var out []NamedHost
	if len(c.Hosts) > 0 {
		for name, h := range c.Hosts {
			out = append(out, NamedHost{Name: name, Host: h})
		}
		sort.Slice(out, func(i, j int) bool {
			li, lj := out[i].SSH == "", out[j].SSH == ""
			if li != lj {
				return li
			}
			return out[i].Name < out[j].Name
		})
		return out
	}
	return []NamedHost{{Name: "local"}}
}

// NamedHost is a Host with its name from the [hosts] table.
type NamedHost struct {
	Name string
	Host
}

// Local says whether the host is this machine.
func (h NamedHost) Local() bool { return h.SSH == "" }

// LocalHost is this machine, if it is among the hosts.
func (c Config) LocalHost() (NamedHost, bool) {
	for _, h := range c.HostList() {
		if h.Local() {
			return h, true
		}
	}
	return NamedHost{}, false
}

// FindHost resolves what $EG_HOST or [defaults] host says: a configured
// name, or an ad hoc user@host reached over ssh. Anything else is an error
// that lists the names there are.
func (c Config) FindHost(want string) (NamedHost, error) {
	hosts := c.HostList()
	for _, h := range hosts {
		if h.Name == want {
			return h, nil
		}
	}
	if strings.Contains(want, "@") {
		return NamedHost{Name: want, Host: Host{SSH: want}}, nil
	}
	names := make([]string, len(hosts))
	for i, h := range hosts {
		names[i] = h.Name
	}
	return NamedHost{}, fmt.Errorf("%q is not a configured host (have %s); a user@host value reaches an unconfigured box", want, strings.Join(names, ", "))
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func (c Config) ProfileNames() []string {
	names := make([]string, 0, len(c.Profiles))
	for n := range c.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// KeyFor is the first key bound to an action, for help text.
func (c Config) KeyFor(action string) string {
	if ks := c.Keys[action]; len(ks) > 0 {
		return ks[0]
	}
	return ""
}
