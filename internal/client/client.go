// Package client talks to the supervisor over its socket. The CLI and the
// TUI both use it, so they share one set of operations.
package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nornscode/egdir/internal/proto"
)

type Client struct {
	conn    net.Conn
	enc     *json.Encoder
	encMu   sync.Mutex
	nextID  atomic.Uint64
	pending sync.Map // id -> chan proto.Response
	Events  chan proto.Event
	closed  chan struct{}
	err     error
}

// Dial connects to the socket. It does not start a daemon; see Connect.
func Dial(socket string) (*Client, error) {
	conn, err := net.DialTimeout("unix", socket, 2*time.Second)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn, enc: json.NewEncoder(conn), Events: make(chan proto.Event, 256), closed: make(chan struct{})}
	go c.read()
	return c, nil
}

// Connect dials, and when nothing answers starts `exe daemon` detached and
// waits for it. Two callers racing here still end with one daemon: the lock
// file decides, and the loser just exits.
func Connect(socket, exe string, logPath string) (*Client, error) {
	c, err := Dial(socket)
	if err == nil {
		if replaced := c.replaceIfStale(exe); !replaced {
			return c, nil
		}
		// The old daemon is leaving; wait for it to let go of the lock, then start a fresh one below.
		WaitGone(socket, 5*time.Second)
	}
	cmd := exec.Command(exe, "daemon")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Born from inside a tmux pane or not, the daemon serves the server its config names.
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TMUX=") && !strings.HasPrefix(kv, "TMUX_PANE=") {
			env = append(env, kv)
		}
	}
	cmd.Env = env
	if logPath != "" {
		if f, ferr := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); ferr == nil {
			cmd.Stdout, cmd.Stderr = f, f
			defer f.Close()
		}
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start daemon: %w", err)
	}
	_ = cmd.Process.Release()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		if c, err = Dial(socket); err == nil {
			return c, nil
		}
		if st, serr := cmd.Process.Wait(); serr == nil && st != nil && st.Exited() {
			break // it lost the lock race to a daemon that is on its way out; nothing to wait for
		}
	}
	return nil, fmt.Errorf("daemon did not answer on %s within 5s; see %s", socket, logPath)
}

func (c *Client) Close() error { return c.conn.Close() }

// WaitGone waits until nothing answers on the socket, or the timeout passes.
func WaitGone(socket string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c, err := Dial(socket)
		if err != nil {
			return
		}
		c.Close()
		time.Sleep(100 * time.Millisecond)
	}
}

// replaceIfStale asks an on-demand daemon built from another binary than
// exe to stop, so the caller can start one that matches. A daemon run as a
// service is left to its service manager. Reports whether it asked.
func (c *Client) replaceIfStale(exe string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var info struct {
		Build   string `json:"build"`
		Service bool   `json:"service"`
	}
	if err := c.Call(ctx, "ping", nil, &info); err != nil || info.Service || info.Build == "" {
		return false
	}
	st, err := os.Stat(exe)
	if err != nil {
		return false
	}
	if info.Build == fmt.Sprintf("%s@%d", exe, st.ModTime().Unix()) {
		return false
	}
	_ = c.Call(ctx, "daemon.stop", nil, nil)
	c.Close()
	return true
}

// Done is closed when the connection drops; Err says why.
func (c *Client) Done() <-chan struct{} { return c.closed }
func (c *Client) Err() error            { return c.err }

func (c *Client) read() {
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var line struct {
			ID    string          `json:"id"`
			Event *proto.Event    `json:"event"`
			Res   json.RawMessage `json:"result"`
			Err   *proto.Error    `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &line) != nil {
			continue
		}
		if line.Event != nil {
			select {
			case c.Events <- *line.Event:
			default:
				// The UI is not draining; tell it to reload rather than block the reader.
				select {
				case c.Events <- proto.Event{Type: "resync"}:
				default:
				}
			}
			continue
		}
		if ch, ok := c.pending.LoadAndDelete(line.ID); ok {
			ch.(chan proto.Response) <- proto.Response{ID: line.ID, Result: line.Res, Error: line.Err}
		}
	}
	c.err = sc.Err()
	if c.err == nil {
		c.err = errors.New("supervisor closed the connection")
	}
	c.pending.Range(func(k, v any) bool {
		c.pending.Delete(k)
		v.(chan proto.Response) <- proto.Response{Error: &proto.Error{Code: proto.ErrUnavailable, Message: c.err.Error()}}
		return true
	})
	close(c.closed)
}

// Call sends one request and decodes the result into out (nil to ignore).
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	id := strconv.FormatUint(c.nextID.Add(1), 10)
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	ch := make(chan proto.Response, 1)
	c.pending.Store(id, ch)
	c.encMu.Lock()
	err := c.enc.Encode(proto.Request{V: proto.Version, ID: id, Method: method, Params: raw})
	c.encMu.Unlock()
	if err != nil {
		c.pending.Delete(id)
		return err
	}
	select {
	case <-ctx.Done():
		c.pending.Delete(id)
		return ctx.Err()
	case resp := <-ch:
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, out)
		}
		return nil
	}
}

// Notify sends a request without waiting for its reply. Requests on one
// connection are handled in order, so keystrokes sent this way stay in
// sequence; the reply is dropped when it arrives.
func (c *Client) Notify(method string, params any) error {
	id := strconv.FormatUint(c.nextID.Add(1), 10)
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	c.encMu.Lock()
	defer c.encMu.Unlock()
	return c.enc.Encode(proto.Request{V: proto.Version, ID: id, Method: method, Params: raw})
}

// Subscribe asks for events after since; they arrive on c.Events.
func (c *Client) Subscribe(ctx context.Context, since uint64) (proto.SubscribeResult, error) {
	var res proto.SubscribeResult
	err := c.Call(ctx, "events.subscribe", proto.SubscribeParams{Since: since}, &res)
	return res, err
}

func (c *Client) State(ctx context.Context) (proto.State, error) {
	var st proto.State
	return st, c.Call(ctx, "state", nil, &st)
}
