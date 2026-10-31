// Package config loads ~/.config/egdir/eg.toml: paths, keys, launch profiles.
// Missing file means defaults. Every error names the key and what would fix it.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type Config struct {
	Paths        Paths                  `toml:"paths"`
	Supervisor   Supervisor             `toml:"supervisor"`
	Tmux         Tmux                   `toml:"tmux"`
	Remote       Remote                 `toml:"remote"`
	Environments map[string]Environment `toml:"environments"`
	Keys         map[string][]string    `toml:"keys"`
	Profiles     map[string]Profile     `toml:"profiles"`
	Defaults     Defaults               `toml:"defaults"`
}

type Paths struct {
	Socket     string `toml:"socket"`
	Database   string `toml:"database"`
	Events     string `toml:"events"`     // where egdir-notify writes <window>.json
	Workspaces string `toml:"workspaces"` // the managed runtime's records
	Projects   string `toml:"projects"`   // ~/projects
	Threads    string `toml:"threads"`    // ~/threads: a directory per thread, a worktree per component inside
	Log        string `toml:"log"`
}

type Supervisor struct {
	Poll            Duration `toml:"poll"`              // how often tmux is read
	StaleAfter      Duration `toml:"stale_after"`       // a working claim older than this is shown as stale
	Containers      Duration `toml:"containers"`        // how often managed containers are read (slower: docker exec)
	ForgetGoneAfter Duration `toml:"forget_gone_after"` // drop the record of a window gone this long; 0 keeps forever
	IdleExit        Duration `toml:"idle_exit"`         // an on-demand daemon exits after this long with no client; 0 never
}

type Tmux struct {
	MainSession string `toml:"main_session"`
	SocketName  string `toml:"socket_name"` // -L; empty for the default server
	ReturnKey   string `toml:"return_key"`  // documentation of the prefix binding that runs `eg back`
	Style       *bool  `toml:"style"`       // on a server of eg's own: hide the status line and bind the return key (default true)
}

// Styled says whether eg sets up its own tmux server's look and keys.
func (t Tmux) Styled() bool { return t.SocketName != "" && (t.Style == nil || *t.Style) }

// Remote names the box to drive from this machine. Empty means "this is the box".
type Remote struct {
	Host string `toml:"host"` // user@host or an ssh config Host; $EG_HOST overrides
}

// Environment is one place agents live: this machine (no host) or a box
// reached over ssh. Each has its own supervisor; the TUI shows them all.
type Environment struct {
	Host    string `toml:"host"`    // user@host or an ssh config Host; empty means this machine
	Session string `toml:"session"` // the tmux session that holds projects there (local only; default [tmux] main_session)
}

type Profile struct {
	Command       []string          `toml:"command"`        // argv; no shell interpretation
	Resume        []string          `toml:"resume"`         // argv to continue the last session in dir
	ResumeSession []string          `toml:"resume_session"` // argv to resume a known session id; {session} is replaced
	Interrupt     []string          `toml:"interrupt"`      // tmux key names to send
	Env           map[string]string `toml:"env"`
	Shell         bool              `toml:"shell"` // when true, Command is one string run by the shell
}

type Defaults struct {
	Profile    string `toml:"profile"`
	Open       string `toml:"open"`        // command that opens a local directory; {dir} is replaced (default: the OS opener)
	OpenRemote string `toml:"open_remote"` // command that opens a directory on a box; {host} and {dir} are replaced (default: VS Code over ssh)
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
	"agent.launch", "agent.resume", "workspace.create", "thread.close",
	"window.close", "window.shell", "window.rename", "window.move_up", "window.move_down",
	"prompt.focus", "panel.focus", "list.focus",
	"view.filter", "view.attention", "view.gone", "view.refresh", "view.list_narrower", "view.list_wider",
	"palette.open", "help.toggle", "app.quit", "env.toggle", "open.dir",
}

func DefaultKeys() map[string][]string {
	return map[string][]string{
		"nav.down": {"j", "down"}, "nav.up": {"k", "up"}, "nav.top": {"g g", "home"}, "nav.bottom": {"G", "end"},
		"nav.page_down": {"ctrl+d", "pgdown"}, "nav.page_up": {"ctrl+u", "pgup"},
		"agent.enter": {"enter"}, "agent.focus": {"f"}, "agent.last": {"'"}, "agent.next_attention": {"n"},
		"agent.interrupt": {"x"}, "agent.ack": {"a"},
		"agent.launch": {"c"}, "agent.resume": {"R"}, "workspace.create": {"C"},
		"window.close": {"D"}, "window.shell": {"s"}, "window.rename": {"e"}, "window.move_up": {"["}, "window.move_down": {"]"},
		"prompt.focus": {"i", "m"}, "panel.focus": {"l", "right"}, "list.focus": {"h", "left"},
		"view.filter": {"/"}, "view.attention": {"A"}, "view.gone": {"."}, "view.refresh": {"r"},
		"view.list_narrower": {"shift+left", "<", "H"}, "view.list_wider": {"shift+right", ">", "L"},
		"palette.open": {"ctrl+p", ":"}, "help.toggle": {"?"}, "app.quit": {"q", "ctrl+c"}, "env.toggle": {"tab", "z"}, "open.dir": {"o"},
	}
}

func Default() Config {
	home, _ := os.UserHomeDir()
	state := filepath.Join(home, ".local/state/egdir")
	return Config{
		Paths: Paths{
			Socket: filepath.Join(state, "eg.sock"), Database: filepath.Join(state, "eg.db"),
			Events: filepath.Join(state, "events"), Workspaces: filepath.Join(state, "workspaces"),
			Projects: filepath.Join(home, "projects"), Threads: filepath.Join(home, "threads"), Log: filepath.Join(state, "eg.log"),
		},
		Supervisor: Supervisor{Poll: Duration{2 * time.Second}, StaleAfter: Duration{10 * time.Minute}, Containers: Duration{6 * time.Second}, ForgetGoneAfter: Duration{7 * 24 * time.Hour}, IdleExit: Duration{15 * time.Minute}},
		Tmux:       Tmux{MainSession: "main", ReturnKey: "g"},
		Keys:       DefaultKeys(),
		Profiles: map[string]Profile{
			"claude": {Command: []string{"claude"}, Resume: []string{"claude", "--continue"}, ResumeSession: []string{"claude", "--resume", "{session}"}, Interrupt: []string{"Escape"}},
			"codex":  {Command: []string{"codex"}, Resume: []string{"codex", "resume", "--last"}, Interrupt: []string{"Escape"}},
			"shell":  {Command: []string{}, Interrupt: []string{"C-c"}},
		},
		Defaults: Defaults{Profile: "claude"},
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
	cfg, err := loadFile(path)
	if h := os.Getenv("EG_HOST"); h != "" {
		cfg.Remote.Host = h
	}
	return cfg, err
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
	// Merge: scalars that were set win; maps merge per entry.
	merge(&cfg, fileCfg, meta)
	return cfg, cfg.Validate()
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
	if set("defaults", "profile") {
		cfg.Defaults.Profile = f.Defaults.Profile
	}
	if set("defaults", "open") {
		cfg.Defaults.Open = f.Defaults.Open
	}
	if set("defaults", "open_remote") {
		cfg.Defaults.OpenRemote = f.Defaults.OpenRemote
	}
	if set("remote", "host") {
		cfg.Remote.Host = f.Remote.Host
	}
	for name, e := range f.Environments {
		if cfg.Environments == nil {
			cfg.Environments = map[string]Environment{}
		}
		cfg.Environments[name] = e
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
	for _, p := range []*string{&cfg.Paths.Socket, &cfg.Paths.Database, &cfg.Paths.Events, &cfg.Paths.Workspaces, &cfg.Paths.Projects, &cfg.Paths.Threads, &cfg.Paths.Log} {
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
			if other, dup := seen[k]; dup && other != action {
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
	for name := range c.Environments {
		if strings.ContainsAny(name, " /:") || name == "" {
			return fmt.Errorf("[environments.%s]: names cannot be empty or contain spaces, '/' or ':'", name)
		}
	}
	return nil
}

// Envs lists the environments to show, local first then by name. With no
// [environments] table, [remote] host alone means one environment named
// "box", and nothing at all means this machine, named "local".
func (c Config) Envs() []NamedEnvironment {
	var out []NamedEnvironment
	if len(c.Environments) > 0 {
		for name, e := range c.Environments {
			out = append(out, NamedEnvironment{Name: name, Environment: e})
		}
		sort.Slice(out, func(i, j int) bool {
			li, lj := out[i].Host == "", out[j].Host == ""
			if li != lj {
				return li
			}
			return out[i].Name < out[j].Name
		})
		return out
	}
	if c.Remote.Host != "" {
		return []NamedEnvironment{{Name: "box", Environment: Environment{Host: c.Remote.Host}}}
	}
	return []NamedEnvironment{{Name: "local"}}
}

type NamedEnvironment struct {
	Name string
	Environment
}

// LocalEnv is the environment for this machine, if one is configured.
func (c Config) LocalEnv() (NamedEnvironment, bool) {
	for _, e := range c.Envs() {
		if e.Host == "" {
			return e, true
		}
	}
	return NamedEnvironment{}, false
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
