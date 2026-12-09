// Package store is the supervisor's SQLite database: workspaces, agents,
// lifecycle events, and where each tmux client came from. Rows are recorded
// intent and observations, never proof that a process is alive; the
// supervisor reconciles them against tmux on every start.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nornscode/egdir/internal/model"
)

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS workspaces (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, kind TEXT NOT NULL, location TEXT, container TEXT,
  session TEXT NOT NULL, state TEXT, created_at INTEGER NOT NULL, seen_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS agents (
  id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL REFERENCES workspaces(id), name TEXT NOT NULL, profile TEXT,
  window_id TEXT, pane_id TEXT, dir TEXT, command TEXT, external_session TEXT,
  lifecycle TEXT NOT NULL, last_activity_at INTEGER,
  activity TEXT, source TEXT, observed_at INTEGER, event TEXT, message TEXT,
  ack_at INTEGER, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
  UNIQUE(workspace_id, name));
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT, agent_id TEXT, workspace_id TEXT, window TEXT,
  kind TEXT NOT NULL, activity TEXT, source TEXT NOT NULL, at INTEGER NOT NULL, received_at INTEGER NOT NULL,
  message TEXT, payload TEXT, dedupe TEXT UNIQUE);
CREATE INDEX IF NOT EXISTS events_agent ON events(agent_id, at);
CREATE TABLE IF NOT EXISTS threads (
  id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, name TEXT NOT NULL, branch TEXT NOT NULL, dir TEXT NOT NULL,
  components TEXT, created_at INTEGER NOT NULL, closed_at INTEGER, UNIQUE(workspace_id, name));
CREATE TABLE IF NOT EXISTS clients (
  tty TEXT PRIMARY KEY, origin_session TEXT, overview_window TEXT, viewer_session TEXT, wrapper_session TEXT,
  agent_id TEXT, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS counters (name TEXT PRIMARY KEY, value INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS services (
  workspace_id TEXT NOT NULL, component TEXT NOT NULL, thread_id TEXT NOT NULL DEFAULT '', port INTEGER NOT NULL,
  window TEXT, started_at INTEGER NOT NULL, PRIMARY KEY(workspace_id, component, thread_id));
`

// Open creates the file and schema if needed. Only the owner can read it.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	// Columns added after the first release; adding twice is the only error expected.
	_, _ = db.Exec(`ALTER TABLE agents ADD COLUMN server_id TEXT`)
	_, _ = db.Exec(`ALTER TABLE agents ADD COLUMN thread_id TEXT`)
	_, _ = db.Exec(`ALTER TABLE agents ADD COLUMN tool TEXT`)
	_, _ = db.Exec(`ALTER TABLE agents ADD COLUMN tool_input TEXT`)
	_, _ = db.Exec(`ALTER TABLE agents ADD COLUMN children TEXT`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN session TEXT`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN prs TEXT`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN reviewed TEXT`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN reviewed_at INTEGER`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN held INTEGER`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN note TEXT`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN planned INTEGER`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN prompt TEXT`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN profile TEXT`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN settled_at INTEGER`)
	_, _ = db.Exec(`ALTER TABLE threads ADD COLUMN opened TEXT`)
	_ = os.Chmod(path, 0o600)
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func unix(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

func fromUnix(v sql.NullInt64) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	return time.Unix(v.Int64, 0)
}

// Workspaces

func (s *Store) PutWorkspace(ctx context.Context, w model.Workspace, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO workspaces(id,name,kind,location,container,session,state,created_at,seen_at)
		VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name, location=excluded.location,
		container=excluded.container, session=excluded.session, state=excluded.state, seen_at=excluded.seen_at`,
		w.ID, w.Name, w.Kind, w.Location, w.Container, w.Session, w.State, now.Unix(), now.Unix())
	return err
}

func (s *Store) Workspaces(ctx context.Context) ([]model.Workspace, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,kind,location,container,session,state FROM workspaces ORDER BY id='main' DESC, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Workspace
	for rows.Next() {
		var w model.Workspace
		var loc, con, st sql.NullString
		if err := rows.Scan(&w.ID, &w.Name, &w.Kind, &loc, &con, &w.Session, &st); err != nil {
			return nil, err
		}
		w.Location, w.Container, w.State = loc.String, con.String, st.String
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) DeleteWorkspace(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM agents WHERE workspace_id=?`, id); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM services WHERE workspace_id=?`, id); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM workspaces WHERE id=?`, id)
	return err
}

// Counters: named integers that survive restarts. The port counter is one
// (docs/services.md): every service on this host takes the next free port
// from it, so two workspaces never hand out the same port.

// Counter reads a named counter; ok is false when it was never set.
func (s *Store) Counter(ctx context.Context, name string) (value int, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT value FROM counters WHERE name=?`, name).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return value, err == nil, err
}

func (s *Store) SetCounter(ctx context.Context, name string, value int) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO counters(name,value) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value`, name, value)
	return err
}

// Services: one row per running copy of a component, the workspace's own
// (thread id "") or a thread's. A row holds the port while the service
// runs and goes when it stops; the supervisor reconciles rows against tmux.

// ServiceRow is a model.Service with the workspace it belongs to.
type ServiceRow struct {
	WorkspaceID string
	model.Service
}

func (s *Store) PutService(ctx context.Context, workspaceID string, svc model.Service) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO services(workspace_id,component,thread_id,port,window,started_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(workspace_id,component,thread_id) DO UPDATE SET port=excluded.port, window=excluded.window, started_at=excluded.started_at`,
		workspaceID, svc.Component, svc.ThreadID, svc.Port, svc.Window, svc.StartedAt.Unix())
	return err
}

func (s *Store) Services(ctx context.Context) ([]ServiceRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT workspace_id,component,thread_id,port,window,started_at FROM services ORDER BY workspace_id, thread_id, component`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ServiceRow
	for rows.Next() {
		var r ServiceRow
		var window sql.NullString
		var started int64
		if err := rows.Scan(&r.WorkspaceID, &r.Component, &r.ThreadID, &r.Port, &window, &started); err != nil {
			return nil, err
		}
		r.Window, r.StartedAt = window.String, time.Unix(started, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteService(ctx context.Context, workspaceID, component, threadID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM services WHERE workspace_id=? AND component=? AND thread_id=?`, workspaceID, component, threadID)
	return err
}

// Agents

const agentCols = `id,workspace_id,name,profile,window_id,pane_id,dir,command,external_session,lifecycle,last_activity_at,
	activity,source,observed_at,event,message,ack_at,created_at,updated_at,server_id,thread_id,tool,tool_input,children`

func scanAgent(sc interface{ Scan(...any) error }) (model.Agent, error) {
	var a model.Agent
	var profile, win, pane, dir, cmd, ext, act, src, ev, msg, srv, thread, tool, toolInput, children sql.NullString
	var lastAct, obs, ack sql.NullInt64
	var created, updated int64
	err := sc.Scan(&a.ID, &a.WorkspaceID, &a.Name, &profile, &win, &pane, &dir, &cmd, &ext, &a.Lifecycle, &lastAct,
		&act, &src, &obs, &ev, &msg, &ack, &created, &updated, &srv, &thread, &tool, &toolInput, &children)
	if err != nil {
		return a, err
	}
	if children.String != "" {
		_ = json.Unmarshal([]byte(children.String), &a.Children)
	}
	a.Profile, a.WindowID, a.PaneID, a.Dir, a.Command, a.ExternalSession, a.ServerID = profile.String, win.String, pane.String, dir.String, cmd.String, ext.String, srv.String
	a.ThreadID = thread.String
	a.LastActivityAt = fromUnix(lastAct)
	a.Observation = model.Observation{Activity: model.Activity(act.String), Source: model.Source(src.String), At: fromUnix(obs), Event: ev.String, Message: msg.String,
		Tool: tool.String, ToolInput: toolInput.String}
	a.AckAt, a.CreatedAt, a.UpdatedAt = fromUnix(ack), time.Unix(created, 0), time.Unix(updated, 0)
	return a, nil
}

func (s *Store) PutAgent(ctx context.Context, a model.Agent) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agents(`+agentCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET workspace_id=excluded.workspace_id, name=excluded.name, profile=excluded.profile,
		window_id=excluded.window_id, pane_id=excluded.pane_id, dir=excluded.dir, command=excluded.command,
		external_session=excluded.external_session, lifecycle=excluded.lifecycle, last_activity_at=excluded.last_activity_at,
		activity=excluded.activity, source=excluded.source, observed_at=excluded.observed_at, event=excluded.event,
		message=excluded.message, ack_at=excluded.ack_at, updated_at=excluded.updated_at, server_id=excluded.server_id,
		thread_id=excluded.thread_id, tool=excluded.tool, tool_input=excluded.tool_input, children=excluded.children`,
		a.ID, a.WorkspaceID, a.Name, a.Profile, a.WindowID, a.PaneID, a.Dir, a.Command, a.ExternalSession, string(a.Lifecycle),
		unix(a.LastActivityAt), string(a.Observation.Activity), string(a.Observation.Source), unix(a.Observation.At),
		a.Observation.Event, a.Observation.Message, unix(a.AckAt), a.CreatedAt.Unix(), a.UpdatedAt.Unix(), a.ServerID,
		a.ThreadID, a.Observation.Tool, a.Observation.ToolInput, childrenJSON(a.Children))
	return err
}

// Threads

func (s *Store) PutThread(ctx context.Context, t model.Thread) error {
	comps, _ := json.Marshal(t.Components)
	prs := ""
	if len(t.PRs) > 0 {
		b, _ := json.Marshal(t.PRs)
		prs = string(b)
	}
	opened := ""
	if len(t.Opened) > 0 {
		b, _ := json.Marshal(t.Opened)
		opened = string(b)
	}
	reviewed := ""
	if len(t.Reviewed) > 0 {
		b, _ := json.Marshal(t.Reviewed)
		reviewed = string(b)
	}
	held, planned := 0, 0
	if t.Held {
		held = 1
	}
	if t.Planned {
		planned = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO threads(id,workspace_id,name,branch,dir,components,created_at,closed_at,session,prs,reviewed,reviewed_at,held,note,planned,prompt,profile,settled_at,opened)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET workspace_id=excluded.workspace_id, name=excluded.name,
		branch=excluded.branch, dir=excluded.dir, components=excluded.components, closed_at=excluded.closed_at, session=excluded.session, prs=excluded.prs,
		reviewed=excluded.reviewed, reviewed_at=excluded.reviewed_at, held=excluded.held, note=excluded.note,
		planned=excluded.planned, prompt=excluded.prompt, profile=excluded.profile, settled_at=excluded.settled_at, opened=excluded.opened`,
		t.ID, t.WorkspaceID, t.Name, t.Branch, t.Dir, string(comps), t.CreatedAt.Unix(), unix(t.ArchivedAt), t.Session, prs,
		reviewed, unix(t.ReviewedAt), held, t.Note, planned, t.Prompt, t.Profile, unix(t.SettledAt), opened)
	return err
}

func (s *Store) Threads(ctx context.Context) ([]model.Thread, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,workspace_id,name,branch,dir,components,created_at,closed_at,session,prs,reviewed,reviewed_at,held,note,planned,prompt,profile,settled_at,opened FROM threads ORDER BY workspace_id, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Thread
	for rows.Next() {
		var t model.Thread
		var comps, session, prs, reviewed, note, prompt, profile, opened sql.NullString
		var created int64
		var closed, reviewedAt, held, planned, settled sql.NullInt64
		if err := rows.Scan(&t.ID, &t.WorkspaceID, &t.Name, &t.Branch, &t.Dir, &comps, &created, &closed, &session, &prs, &reviewed, &reviewedAt, &held, &note, &planned, &prompt, &profile, &settled, &opened); err != nil {
			return nil, err
		}
		if reviewed.String != "" {
			_ = json.Unmarshal([]byte(reviewed.String), &t.Reviewed)
		}
		t.ReviewedAt, t.Held, t.Note = fromUnix(reviewedAt), held.Int64 == 1, note.String
		t.Planned, t.Prompt, t.Profile = planned.Int64 == 1, prompt.String, profile.String
		if comps.String != "" {
			_ = json.Unmarshal([]byte(comps.String), &t.Components)
		}
		if prs.String != "" {
			_ = json.Unmarshal([]byte(prs.String), &t.PRs)
		}
		if opened.String != "" {
			_ = json.Unmarshal([]byte(opened.String), &t.Opened)
		}
		t.Session = session.String
		// The closed_at column holds ArchivedAt: archiving was called closing.
		t.CreatedAt, t.ArchivedAt, t.SettledAt = time.Unix(created, 0), fromUnix(closed), fromUnix(settled)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) DeleteThread(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM threads WHERE id=?`, id)
	return err
}

// childrenJSON is the agent's count as its column holds it; nothing counted is NULL.
func childrenJSON(c model.Children) any {
	if c == (model.Children{}) {
		return nil
	}
	b, _ := json.Marshal(c)
	return string(b)
}

func (s *Store) Agents(ctx context.Context) ([]model.Agent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentCols+` FROM agents ORDER BY workspace_id, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAgent(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agents WHERE id=?`, id)
	return err
}

// Events

// EventRecord is one row of history.
type EventRecord struct {
	ID          int64
	AgentID     string
	WorkspaceID string
	Window      string
	Kind        string
	Activity    model.Activity
	Source      model.Source
	At          time.Time
	ReceivedAt  time.Time
	Message     string
	Payload     any
	Dedupe      string
}

// ErrDuplicate means the same event (by dedupe key) was already recorded.
var ErrDuplicate = errors.New("duplicate event")

func (s *Store) AddEvent(ctx context.Context, e EventRecord) error {
	var payload []byte
	if e.Payload != nil {
		payload, _ = json.Marshal(e.Payload)
	}
	var dedupe any
	if e.Dedupe != "" {
		dedupe = e.Dedupe
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO events(agent_id,workspace_id,window,kind,activity,source,at,received_at,message,payload,dedupe)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, e.AgentID, e.WorkspaceID, e.Window, e.Kind, string(e.Activity), string(e.Source),
		e.At.Unix(), e.ReceivedAt.Unix(), e.Message, string(payload), dedupe)
	if err != nil && isUnique(err) {
		return ErrDuplicate
	}
	return err
}

func isUnique(err error) bool {
	return err != nil && (contains(err.Error(), "UNIQUE constraint failed") || contains(err.Error(), "constraint failed"))
}

func contains(s, sub string) bool { return len(sub) <= len(s) && (s == sub || indexOf(s, sub) >= 0) }

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func (s *Store) Events(ctx context.Context, agentID string, limit int) ([]EventRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,agent_id,workspace_id,window,kind,activity,source,at,received_at,message FROM events
		WHERE (?='' OR agent_id=?) ORDER BY at DESC, id DESC LIMIT ?`, agentID, agentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EventRecord
	for rows.Next() {
		var e EventRecord
		var agent, ws, win, act, msg sql.NullString
		var at, rec int64
		if err := rows.Scan(&e.ID, &agent, &ws, &win, &e.Kind, &act, &e.Source, &at, &rec, &msg); err != nil {
			return nil, err
		}
		e.AgentID, e.WorkspaceID, e.Window, e.Activity, e.Message = agent.String, ws.String, win.String, model.Activity(act.String), msg.String
		e.At, e.ReceivedAt = time.Unix(at, 0), time.Unix(rec, 0)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Clients: where a tmux client was before eg moved it, so `eg back` can return it.

type ClientRecord struct {
	TTY            string
	OriginSession  string // the session the client was attached to before focus
	OverviewWindow string // the TUI's window id, if the TUI runs inside tmux
	ViewerSession  string // the client's private grouped session, if any
	WrapperSession string // a private session holding a container attach window, if any
	AgentID        string
	UpdatedAt      time.Time
}

func (s *Store) PutClient(ctx context.Context, c ClientRecord) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO clients(tty,origin_session,overview_window,viewer_session,wrapper_session,agent_id,updated_at)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(tty) DO UPDATE SET origin_session=excluded.origin_session, overview_window=excluded.overview_window,
		viewer_session=excluded.viewer_session, wrapper_session=excluded.wrapper_session, agent_id=excluded.agent_id, updated_at=excluded.updated_at`,
		c.TTY, c.OriginSession, c.OverviewWindow, c.ViewerSession, c.WrapperSession, c.AgentID, c.UpdatedAt.Unix())
	return err
}

func (s *Store) Client(ctx context.Context, tty string) (ClientRecord, bool, error) {
	var c ClientRecord
	var o, ov, v, w, a sql.NullString
	var up int64
	err := s.db.QueryRowContext(ctx, `SELECT tty,origin_session,overview_window,viewer_session,wrapper_session,agent_id,updated_at FROM clients WHERE tty=?`, tty).
		Scan(&c.TTY, &o, &ov, &v, &w, &a, &up)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	c.OriginSession, c.OverviewWindow, c.ViewerSession, c.WrapperSession, c.AgentID = o.String, ov.String, v.String, w.String, a.String
	c.UpdatedAt = time.Unix(up, 0)
	return c, true, nil
}

func (s *Store) DeleteClient(ctx context.Context, tty string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM clients WHERE tty=?`, tty)
	return err
}

func (s *Store) Clients(ctx context.Context) ([]ClientRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tty,origin_session,overview_window,viewer_session,wrapper_session,agent_id,updated_at FROM clients`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClientRecord
	for rows.Next() {
		var c ClientRecord
		var o, ov, v, w, a sql.NullString
		var up int64
		if err := rows.Scan(&c.TTY, &o, &ov, &v, &w, &a, &up); err != nil {
			return nil, err
		}
		c.OriginSession, c.OverviewWindow, c.ViewerSession, c.WrapperSession, c.AgentID = o.String, ov.String, v.String, w.String, a.String
		c.UpdatedAt = time.Unix(up, 0)
		out = append(out, c)
	}
	return out, rows.Err()
}
