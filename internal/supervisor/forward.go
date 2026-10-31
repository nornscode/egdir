package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

// Events from inside a workspace container cannot reach Fulla themselves:
// the hook there has no route to EGDIR_NOTIFY_URL and no socket. The
// supervisor is the one that reads them, so it forwards the ones Fulla
// relays, a `waiting` report, with the same body the host hook sends.
// Settings come from ~/.config/egdir/env like egdir-notify's; the values are
// used, never logged.

// Forwarder posts hook-shaped events to a URL with a bearer token.
type Forwarder struct {
	URL    string
	Secret string
	Client *http.Client
	log    func(string, ...any)
}

// envFile reads KEY=value lines (optionally `export KEY=value`) from path.
func envFile(path string) map[string]string {
	values := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return values
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "export ")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			values[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `'"`)
		}
	}
	return values
}

// NewForwarderFromEnv builds the forwarder from ~/.config/egdir/env, or
// returns nil when no URL is configured.
func NewForwarderFromEnv(logf func(string, ...any)) *Forwarder {
	home, _ := os.UserHomeDir()
	settings := envFile(filepath.Join(home, ".config/egdir/env"))
	for _, k := range []string{"EGDIR_NOTIFY_URL", "EGDIR_NOTIFY_SECRET"} {
		if v := os.Getenv(k); v != "" {
			settings[k] = v
		}
	}
	if settings["EGDIR_NOTIFY_URL"] == "" {
		return nil
	}
	return &Forwarder{URL: settings["EGDIR_NOTIFY_URL"], Secret: settings["EGDIR_NOTIFY_SECRET"], Client: &http.Client{Timeout: 5 * time.Second}, log: logf}
}

// body is what box/egdir-notify sends, so Fulla's route reads either.
type body struct {
	Host             string  `json:"host"`
	Window           string  `json:"window"`
	At               string  `json:"at"`
	Event            string  `json:"event"`
	SessionID        *string `json:"session_id"`
	Cwd              *string `json:"cwd"`
	Message          *string `json:"message"`
	Title            *string `json:"title"`
	NotificationType *string `json:"notification_type"`
	State            string  `json:"state"`
	Thread           *string `json:"thread,omitempty"`     // the thread the window belongs to, by name
	Tool             *string `json:"tool,omitempty"`       // a permission ask: the tool Claude wants to run
	ToolInput        *string `json:"tool_input,omitempty"` // and its argument, shortened
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Post sends one event; failures are logged without the URL or token.
func (f *Forwarder) Post(ctx context.Context, host, window string, p proto.ReportParams, state model.Activity) {
	b := body{Host: host, Window: window, At: p.At.UTC().Format("2006-01-02T15:04:05Z"), Event: p.Event, SessionID: optional(p.SessionID),
		Cwd: optional(p.Cwd), Message: optional(p.Message), NotificationType: optional(p.NotificationType), State: string(state),
		Thread: optional(p.Thread), Tool: optional(p.Tool), ToolInput: optional(p.ToolInput)}
	data, _ := json.Marshal(b)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.URL, bytes.NewReader(data))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+f.Secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.Client.Do(req)
	if err != nil {
		if f.log != nil {
			f.log("forward %s: request failed", window)
		}
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 && f.log != nil {
		f.log("forward %s: HTTP %d", window, resp.StatusCode)
	}
}
