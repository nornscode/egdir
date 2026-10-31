package supervisor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/model"
	"github.com/nornscode/egdir/internal/proto"
)

func TestForwarderPostsHookShapedBody(t *testing.T) {
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	f := &Forwarder{URL: srv.URL, Secret: "s3", Client: srv.Client()}
	at := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	f.Post(context.Background(), "niflheim", "demo-a:claude", proto.ReportParams{Event: "Notification", NotificationType: "permission_prompt",
		Message: "may I?", SessionID: "s-1", At: at, Thread: "fix-login", Tool: "Bash", ToolInput: "rm -rf build"}, model.ActivityWaiting)
	if auth != "Bearer s3" {
		t.Fatalf("auth %q", auth)
	}
	if got["window"] != "demo-a:claude" || got["state"] != "waiting" || got["event"] != "Notification" || got["at"] != "2026-10-30T09:00:00Z" ||
		got["message"] != "may I?" || got["session_id"] != "s-1" || got["host"] != "niflheim" {
		t.Fatalf("body %v", got)
	}
	if _, ok := got["cwd"]; !ok || got["cwd"] != nil {
		t.Fatalf("cwd should be present and null like the hook's: %v", got["cwd"])
	}
	if got["thread"] != "fix-login" || got["tool"] != "Bash" || got["tool_input"] != "rm -rf build" {
		t.Fatalf("thread and ask fields missing: %v", got)
	}
}

// Without a thread or an ask the new fields stay out of the body, so Fulla's route sees the old shape.
func TestForwarderOmitsThreadAndAskWhenAbsent(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()
	f := &Forwarder{URL: srv.URL, Client: srv.Client()}
	f.Post(context.Background(), "h", "w", proto.ReportParams{Event: "Stop", At: time.Now()}, model.ActivityIdle)
	for _, k := range []string{"thread", "tool", "tool_input"} {
		if _, ok := got[k]; ok {
			t.Fatalf("%s should be omitted: %v", k, got)
		}
	}
}

func TestEnvFileReadsExportsAndQuotes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "env")
	_ = os.WriteFile(p, []byte("# comment\nexport EGDIR_NOTIFY_URL='https://x/egdir/hook'\nEGDIR_NOTIFY_SECRET=\"abc\"\n"), 0o600)
	v := envFile(p)
	if v["EGDIR_NOTIFY_URL"] != "https://x/egdir/hook" || v["EGDIR_NOTIFY_SECRET"] != "abc" {
		t.Fatalf("%v", v)
	}
}

// Only managed-workspace waiting reports are forwarded; main's hook already forwards its own.
func TestReportForwardsOnlyManagedWaiting(t *testing.T) {
	hits := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		hits <- b["window"].(string) + "/" + b["state"].(string)
	}))
	defer srv.Close()
	tsrv := testServer(t)
	dir := t.TempDir()
	ctx := context.Background()
	if _, err := tsrv.NewSession(ctx, "main", "claude", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, tsrv, dir)
	defer st.Close()
	svc.forward = &Forwarder{URL: srv.URL, Client: srv.Client()}
	svc.Reconcile(ctx)
	svc.mu.Lock()
	svc.workspaces["ws1"] = &model.Workspace{ID: "ws1", Name: "demo-a", Kind: "managed", Container: "c", Session: "work", State: "ready"}
	svc.mu.Unlock()
	now := time.Now()
	_ = svc.Report(ctx, proto.ReportParams{Window: "claude", Event: "Notification", NotificationType: "permission_prompt", At: now})                                   // main: not forwarded
	_ = svc.Report(ctx, proto.ReportParams{Workspace: "ws1", Window: "norns", Event: "UserPromptSubmit", At: now})                                                     // working: not forwarded
	_ = svc.Report(ctx, proto.ReportParams{Workspace: "ws1", Window: "norns", Event: "Notification", NotificationType: "permission_prompt", At: now.Add(time.Second)}) // forwarded
	_ = svc.Report(ctx, proto.ReportParams{Workspace: "ws1", Window: "norns", Event: "Notification", NotificationType: "permission_prompt", At: now.Add(time.Second)}) // duplicate: dropped
	select {
	case h := <-hits:
		if h != "demo-a:norns/waiting" {
			t.Fatalf("forwarded %q", h)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("managed waiting event was not forwarded")
	}
	select {
	case h := <-hits:
		t.Fatalf("extra forward %q", h)
	case <-time.After(500 * time.Millisecond):
	}
}
