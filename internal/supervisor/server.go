package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/nornscode/egdir/internal/proto"
)

// build identifies the binary this process started from: its path and the
// modification time it had then, so a client can tell whether the daemon it
// reached is the same build as itself even after the file was rebuilt.
var build = func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	st, err := os.Stat(exe)
	if err != nil {
		return exe
	}
	return fmt.Sprintf("%s@%d", exe, st.ModTime().Unix())
}()

// Build is what this process reports as its build.
func Build() string { return build }

// Daemon runs one supervisor behind a Unix socket. A lock file makes two
// starts resolve to one daemon: the loser exits, the winner removes any stale
// socket left by a crash. The socket is owner-only.
type Daemon struct {
	svc      *Service
	socket   string
	lockPath string
	lock     *os.File
}

// ErrAlreadyRunning means another daemon holds the lock.
var ErrAlreadyRunning = errors.New("another eg daemon is running")

func NewDaemon(svc *Service, socket string) *Daemon {
	return &Daemon{svc: svc, socket: socket, lockPath: socket + ".lock"}
}

// Serve takes the lock, listens, starts the service, and blocks until ctx ends.
// Every way out leaves a line in the log saying why: an on-demand daemon
// that vanished with nothing in its log once cost an afternoon.
func (d *Daemon) Serve(ctx context.Context) (err error) {
	defer func() {
		switch {
		case err == ErrAlreadyRunning:
			d.svc.log.Print("another daemon holds the lock; exiting")
		case err != nil:
			d.svc.log.Printf("exiting: %v", err)
		case ctx.Err() != nil:
			d.svc.log.Printf("exiting: %v", context.Cause(ctx))
		default:
			d.svc.log.Printf("exiting: %s", d.svc.stopReason())
		}
	}()
	if len(d.socket) > 100 {
		return fmt.Errorf("socket path %q is longer than Unix sockets allow; set [paths] socket to a shorter path", d.socket)
	}
	if err := os.MkdirAll(filepath.Dir(d.socket), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(d.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	// A daemon that was just asked to stop may hold the lock for a moment longer; give it that moment.
	locked := false
	for tries := 0; tries < 30 && !locked; tries++ {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			locked = true
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !locked {
		f.Close()
		return ErrAlreadyRunning
	}
	d.lock = f
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }()
	// Holding the lock, any existing socket file is stale.
	_ = os.Remove(d.socket)
	old := syscall.Umask(0o077)
	ln, err := net.Listen("unix", d.socket)
	syscall.Umask(old)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	_ = os.Chmod(d.socket, 0o600)
	defer ln.Close()
	if err := d.svc.Start(ctx); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	d.svc.log.Printf("listening on %s", d.socket)
	go func() {
		select {
		case <-ctx.Done():
		case <-d.svc.Done():
		}
		ln.Close()
		// Take our socket away now, before a successor makes its own at this path.
		_ = os.Remove(d.socket)
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || isStopped(d.svc) {
				// Let open connections see the close before we go.
				time.Sleep(300 * time.Millisecond)
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		go d.serveConn(ctx, conn)
	}
}

type connWriter struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func (w *connWriter) send(v any) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.enc.Encode(v)
}

func isStopped(s *Service) bool {
	select {
	case <-s.Done():
		return true
	default:
		return false
	}
}

func (d *Daemon) serveConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	d.svc.ClientOpened()
	defer d.svc.ClientClosed()
	w := &connWriter{enc: json.NewEncoder(conn)}
	var sub *Sub
	defer func() {
		if sub != nil {
			d.svc.hub.Unsubscribe(sub)
		}
	}()
	rd := bufio.NewReaderSize(conn, 256*1024)
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			return
		}
		var req proto.Request
		if err := json.Unmarshal(line, &req); err != nil {
			_ = w.send(proto.Response{V: proto.Version, Error: &proto.Error{Code: proto.ErrBadRequest, Message: "not a JSON request line"}})
			continue
		}
		if req.V != proto.Version {
			_ = w.send(proto.Response{V: proto.Version, ID: req.ID, Error: &proto.Error{Code: proto.ErrBadRequest, Message: fmt.Sprintf("protocol v%d; this daemon speaks v%d", req.V, proto.Version)}})
			continue
		}
		if req.Method == "events.subscribe" {
			var p proto.SubscribeParams
			_ = json.Unmarshal(req.Params, &p)
			if sub != nil {
				d.svc.hub.Unsubscribe(sub)
			}
			var replay []proto.Event
			var resync bool
			sub, replay, resync = d.svc.hub.Subscribe(p.Since)
			reply(w, req.ID, proto.SubscribeResult{Seq: d.svc.hub.Seq(), Resync: resync}, nil)
			for _, ev := range replay {
				_ = w.send(proto.Push{V: proto.Version, Event: ptr(ev)})
			}
			go pump(ctx, w, sub)
			continue
		}
		if concurrent[req.Method] {
			go d.serve(ctx, w, req)
			continue
		}
		d.serve(ctx, w, req)
	}
}

// concurrent are the requests that only read and may be slow: they run
// beside the connection's others, so a desk pull does not wait behind one.
var concurrent = map[string]bool{"thread.stat": true, "thread.prs": true, "agent.peek": true}

// serve answers one request, and logs one slow enough for a person to feel.
func (d *Daemon) serve(ctx context.Context, w *connWriter, req proto.Request) {
	t0 := time.Now()
	result, perr := d.dispatch(ctx, req)
	if took := time.Since(t0); took > 500*time.Millisecond {
		d.svc.log.Printf("%s took %v", req.Method, took.Round(time.Millisecond))
	}
	reply(w, req.ID, result, perr)
}

func reply(w *connWriter, id string, result any, perr *proto.Error) {
	resp := proto.Response{V: proto.Version, ID: id}
	if perr != nil {
		resp.Error = perr
	} else {
		raw, err := json.Marshal(result)
		if err != nil {
			resp.Error = &proto.Error{Code: proto.ErrInternal, Message: err.Error()}
		} else {
			resp.Result = raw
		}
	}
	_ = w.send(resp)
}

// pump forwards a subscription to the connection. When the hub had to drop
// events for this subscriber, a resync push tells the client to reload.
func pump(ctx context.Context, w *connWriter, sub *Sub) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.C:
			if !ok {
				return
			}
			if sub.NeedsResync() {
				if err := w.send(proto.Push{V: proto.Version, Event: &proto.Event{Type: "resync", At: time.Now()}}); err != nil {
					return
				}
			}
			if err := w.send(proto.Push{V: proto.Version, Event: &ev}); err != nil {
				return
			}
		}
	}
}

func decode[T any](raw json.RawMessage) (T, *proto.Error) {
	var v T
	if len(raw) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, &proto.Error{Code: proto.ErrBadRequest, Message: "params: " + err.Error()}
	}
	return v, nil
}

func (d *Daemon) dispatch(ctx context.Context, req proto.Request) (any, *proto.Error) {
	s := d.svc
	switch req.Method {
	case "daemon.stop":
		if os.Getenv("INVOCATION_ID") != "" {
			return nil, &proto.Error{Code: proto.ErrBadRequest, Message: "this supervisor is a systemd service; systemctl --user stop eg-daemon"}
		}
		s.StopFor("a client asked (daemon.stop)")
		return map[string]bool{"ok": true}, nil
	case "ping":
		return map[string]any{"pid": os.Getpid(), "host": s.host, "seq": s.hub.Seq(), "build": Build(), "service": os.Getenv("INVOCATION_ID") != ""}, nil
	case "state":
		return s.State(), nil
	case "agent.get":
		p, perr := decode[proto.AgentRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.Agent(p.Agent)
	case "agent.history":
		p, perr := decode[struct {
			proto.AgentRef
			Limit int `json:"limit"`
		}](req.Params)
		if perr != nil {
			return nil, perr
		}
		if p.Limit <= 0 {
			p.Limit = 50
		}
		evs, perr := s.History(ctx, p.Agent, p.Limit)
		return evs, perr
	case "agent.focus":
		p, perr := decode[proto.FocusParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.Focus(ctx, p)
	case "desk.pull":
		p, perr := decode[proto.DeskParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.DeskPull(ctx, p)
	case "desk.release":
		p, perr := decode[proto.DeskParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.DeskRelease(ctx, p)
	case "desk.list":
		p, perr := decode[proto.DeskClearParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.DeskList(ctx, p.Client)
	case "desk.stage":
		p, perr := decode[proto.DeskStageParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.DeskStage(ctx, p)
	case "desk.clear":
		p, perr := decode[proto.DeskClearParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return map[string]bool{"ok": true}, s.DeskClear(ctx, p)
	case "focus.release":
		p, perr := decode[proto.ReleaseParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return map[string]bool{"ok": true}, s.Release(ctx, p.Session)
	case "client.back":
		p, perr := decode[proto.BackParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.Back(ctx, p.TTY)
	case "client.leave":
		p, perr := decode[proto.BackParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return map[string]bool{"ok": true}, s.Leave(ctx, p.TTY)
	case "agent.interrupt":
		p, perr := decode[proto.AgentRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return map[string]bool{"ok": true}, s.Interrupt(ctx, p.Agent)
	case "agent.send":
		p, perr := decode[proto.SendParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return map[string]bool{"ok": true}, s.Send(ctx, p)
	case "agent.peek":
		p, perr := decode[proto.PeekParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		text, perr := s.Peek(ctx, p)
		return proto.PeekResult{Text: text}, perr
	case "agent.reset":
		p, perr := decode[proto.AgentRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.Reset(ctx, p.Agent)
	case "agent.forget":
		p, perr := decode[proto.AgentRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return map[string]bool{"ok": true}, s.Forget(ctx, p.Agent)
	case "agent.ack":
		p, perr := decode[proto.AgentRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.Ack(ctx, p.Agent)
	case "window.kill":
		p, perr := decode[proto.AgentRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.Kill(ctx, p.Agent)
	case "window.rename":
		p, perr := decode[proto.RenameParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.Rename(ctx, p)
	case "window.move":
		p, perr := decode[proto.MoveParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.Move(ctx, p)
	case "agent.launch":
		p, perr := decode[proto.LaunchParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		if p.Thread != "" {
			return s.launchInThread(ctx, p)
		}
		if perr := s.launchOutsideThread(p); perr != nil {
			return nil, perr
		}
		return s.Launch(ctx, p)
	case "workspace.new":
		p, perr := decode[proto.WorkspaceNewParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.NewWorkspace(ctx, p)
	case "workspace.start":
		p, perr := decode[proto.WorkspaceRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.StartWorkspace(ctx, p)
	case "workspace.stop":
		p, perr := decode[proto.WorkspaceRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.StopWorkspace(ctx, p)
	case "workspace.rm":
		p, perr := decode[proto.WorkspaceRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.RemoveWorkspace(ctx, p)
	case "workspace.up":
		p, perr := decode[proto.WorkspaceUpParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.UpWorkspace(ctx, p)
	case "workspace.down":
		p, perr := decode[proto.WorkspaceDownParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.DownWorkspace(ctx, p)
	case "workspace.snapshot":
		p, perr := decode[proto.WorkspaceSnapshotParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.SnapshotWorkspace(ctx, p)
	case "event.report":
		p, perr := decode[proto.ReportParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return map[string]bool{"ok": true}, s.Report(ctx, p)
	case "thread.new":
		p, perr := decode[proto.ThreadNewParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadNew(ctx, p)
	case "thread.settle":
		p, perr := decode[proto.ThreadSettleParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadSettle(ctx, p)
	case "thread.archive", "thread.close": // thread.close: an eg from before settling
		p, perr := decode[proto.ThreadArchiveParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadArchive(ctx, p)
	case "thread.serve":
		p, perr := decode[proto.ThreadServeParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadServe(ctx, p)
	case "thread.shell":
		p, perr := decode[proto.ThreadShellParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadShell(ctx, p)
	case "thread.resume":
		p, perr := decode[proto.ThreadResumeParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadResume(ctx, p)
	case "thread.pr":
		p, perr := decode[proto.ThreadPRParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadPR(ctx, p)
	case "thread.list":
		return s.Threads(ctx)
	case "thread.start":
		p, perr := decode[proto.ThreadStartParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadStart(ctx, p)
	case "thread.stat":
		p, perr := decode[proto.ThreadRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadStat(ctx, p)
	case "thread.prs":
		p, perr := decode[proto.ThreadRef](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadPRs(ctx, p)
	case "thread.diff":
		p, perr := decode[proto.ThreadDiffParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadDiff(ctx, p)
	case "thread.comment":
		p, perr := decode[proto.ThreadCommentParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadComment(ctx, p)
	case "thread.hold":
		p, perr := decode[proto.ThreadHoldParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.ThreadHold(ctx, p)
	case "desk.diff":
		p, perr := decode[proto.DeskDiffParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.DeskDiff(ctx, p)
	case "transcript.read":
		p, perr := decode[proto.TranscriptParams](req.Params)
		if perr != nil {
			return nil, perr
		}
		return s.Transcript(ctx, p)
	case "reconcile":
		s.Reconcile(ctx)
		s.pollHookFiles(ctx)
		return s.State(), nil
	}
	return nil, &proto.Error{Code: proto.ErrBadRequest, Message: "unknown method " + req.Method}
}

var _ = io.EOF
