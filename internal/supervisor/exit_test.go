package supervisor

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Every way a daemon leaves says why in its log.
func TestDaemonLogsWhyItExits(t *testing.T) {
	srv := testServer(t)
	for _, tc := range []struct {
		name string
		end  func(svc *Service, cancel context.CancelCauseFunc)
		want string
	}{
		{"asked", func(svc *Service, _ context.CancelCauseFunc) { svc.StopFor("a client asked (daemon.stop)") }, "exiting: a client asked (daemon.stop)"},
		{"idle", func(svc *Service, _ context.CancelCauseFunc) {
			svc.Idle, svc.lastClient = time.Millisecond, time.Now().Add(-time.Hour)
			svc.maybeIdleExit()
		}, "exiting: no client for 1ms"},
		{"signal", func(_ *Service, cancel context.CancelCauseFunc) { cancel(errors.New("signal terminated")) }, "exiting: signal terminated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "egx") // a short path: Unix sockets allow ~100 bytes
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			svc, st := testService(t, srv, dir)
			defer st.Close()
			buf := &lockedBuf{}
			svc.log = log.New(buf, "", 0)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			done := make(chan error, 1)
			go func() { done <- NewDaemon(svc, filepath.Join(dir, "s")).Serve(ctx) }()
			deadline := time.Now().Add(10 * time.Second)
			for !strings.Contains(buf.String(), "listening") && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			tc.end(svc, cancel)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("daemon did not exit")
			}
			if !strings.Contains(buf.String(), tc.want) {
				t.Fatalf("log has no %q:\n%s", tc.want, buf.String())
			}
		})
	}
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }
