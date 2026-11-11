package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A hook file for a window that is gone, with no agent standing for it, is
// dropped by the poll instead of making a gone agent on every pass.
func TestOrphanHookFileIsDropped(t *testing.T) {
	dir := t.TempDir()
	srv := testServer(t)
	svc, st := testService(t, srv, dir)
	defer st.Close()
	ctx := context.Background()
	svc.Reconcile(ctx)
	if err := os.MkdirAll(svc.cfg.Paths.Events, 0o755); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(svc.cfg.Paths.Events, "long-gone.json")
	body := `{"workspace":"main","window":"long-gone","event":"Stop","state":"idle","at":"` + time.Now().UTC().Format(time.RFC3339) + `"}`
	if err := os.WriteFile(orphan, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	before := len(svc.State().Agents)
	svc.pollHookFiles(ctx)
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("the orphan hook file is still there")
	}
	if after := len(svc.State().Agents); after != before {
		t.Fatalf("the orphan made an agent: %d before, %d after", before, after)
	}
}
