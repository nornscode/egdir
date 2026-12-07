package config

// A host can be turned off: eg neither dials it nor warns that it is
// unreachable until it is turned on. That is how things are today, not
// what the host is, so it is kept beside the socket, not in eg.toml.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

func (c Config) hostsOffPath() string {
	return filepath.Join(filepath.Dir(c.Paths.Socket), "hosts-off.json")
}

// HostsOff is the names of the hosts turned off.
func (c Config) HostsOff() map[string]bool {
	off := map[string]bool{}
	data, err := os.ReadFile(c.hostsOffPath())
	if err != nil {
		return off
	}
	var names []string
	_ = json.Unmarshal(data, &names)
	for _, n := range names {
		off[n] = true
	}
	return off
}

// SetHostOff turns a configured host off or on.
func (c Config) SetHostOff(name string, off bool) error {
	if _, ok := c.Hosts[name]; !ok {
		return fmt.Errorf("%q is not a configured host", name)
	}
	set := c.HostsOff()
	if off {
		set[name] = true
	} else {
		delete(set, name)
	}
	names := []string{}
	for n := range set {
		names = append(names, n)
	}
	slices.Sort(names)
	data, _ := json.Marshal(names)
	if err := os.MkdirAll(filepath.Dir(c.hostsOffPath()), 0o755); err != nil {
		return err
	}
	return os.WriteFile(c.hostsOffPath(), append(data, '\n'), 0o644)
}
