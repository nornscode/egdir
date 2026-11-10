package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The record eg leaves for a terminal it attached itself to is read once
// and then gone, names the tty by its base name, and is absent for a
// terminal nobody recorded.
func TestOwnClientRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "own-client")
	if _, ok := ownClientPID(dir, "/dev/ttys007"); ok {
		t.Fatal("a record for a tty nobody attached")
	}
	if err := writeOwnClient(dir, "/dev/ttys007", 4242); err != nil {
		t.Fatal(err)
	}
	if pid, ok := ownClientPID(dir, "/dev/ttys007"); !ok || pid != 4242 {
		t.Fatalf("got %d %v, want 4242", pid, ok)
	}
	if _, err := os.Stat(filepath.Join(dir, "ttys007")); !os.IsNotExist(err) {
		t.Fatal("the record outlived its read")
	}
	if _, ok := ownClientPID(dir, "/dev/ttys007"); ok {
		t.Fatal("read twice")
	}
}
