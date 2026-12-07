package config

import (
	"path/filepath"
	"testing"
)

func TestHostOffIsRemembered(t *testing.T) {
	c := Config{Paths: Paths{Socket: filepath.Join(t.TempDir(), "eg.sock")}, Hosts: map[string]Host{"box": {SSH: "me@box"}}}
	if c.HostsOff()["box"] {
		t.Fatal("a host starts on")
	}
	if err := c.SetHostOff("box", true); err != nil {
		t.Fatal(err)
	}
	if !c.HostsOff()["box"] {
		t.Fatal("box should be off")
	}
	if err := c.SetHostOff("nope", true); err == nil {
		t.Fatal("an unknown host cannot be turned off")
	}
	if err := c.SetHostOff("box", false); err != nil || c.HostsOff()["box"] {
		t.Fatalf("box should be on again: %v", err)
	}
}
