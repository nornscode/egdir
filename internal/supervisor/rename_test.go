package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nornscode/egdir/internal/model"
)

// A window renamed to a name a closed window had takes the name: the gone
// agent is forgotten, or its row would refuse the live one's for good.
func TestRenameOntoGoneName(t *testing.T) {
	srv := testServer(t)
	ctx := context.Background()
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "demo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewSession(ctx, "main", "old", proj, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.NewWindow(ctx, "main", "other", proj, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	waitCommand(t, srv, "main:old", "sleep")
	waitCommand(t, srv, "main:other", "sleep")
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.Reconcile(ctx)

	if err := srv.KillWindow(ctx, "main:old"); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	if err := srv.RenameWindow(ctx, "main:other", "old"); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)

	rows, err := st.Agents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "old" || rows[0].Lifecycle != model.LifecycleLive {
		t.Fatalf("stored agents: %+v", rows)
	}
}
