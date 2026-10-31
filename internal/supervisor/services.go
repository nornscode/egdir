package supervisor

import (
	"context"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/proto"
)

// Servers and tunnels: what else is running in a workspace besides agents.
// All of it is observed, never configured: listening sockets, docker port
// mappings, and processes that look like tunnels.

// hostListeners reads `ss -ltnpH`: listening TCP sockets with their process.
func hostListeners(ctx context.Context) []proto.Service {
	if runtime.GOOS != "linux" {
		return nil
	}
	out, err := exec.CommandContext(ctx, "ss", "-ltnpH").Output()
	if err != nil {
		return nil
	}
	return parseSS(string(out))
}

var ssUsers = regexp.MustCompile(`users:\(\("([^"]+)",pid=(\d+)`)

func parseSS(out string) []proto.Service {
	var svcs []proto.Service
	seen := map[int]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[0] != "LISTEN" {
			continue
		}
		addr := f[3]
		i := strings.LastIndex(addr, ":")
		if i < 0 {
			continue
		}
		port, err := strconv.Atoi(addr[i+1:])
		if err != nil || port == 22 || seen[port] {
			continue // ssh is a given; a port bound on v4 and v6 is one server
		}
		seen[port] = true
		s := proto.Service{Port: port, Bind: strings.Trim(addr[:i], "[]")}
		if m := ssUsers.FindStringSubmatch(line); m != nil {
			s.Proc = m[1]
			s.PID, _ = strconv.Atoi(m[2])
		}
		svcs = append(svcs, s)
	}
	return svcs
}

// containerListeners reads /proc/net/tcp{,6} inside a container and names
// the owning process by socket inode, in one docker exec.
const containerListenScript = `cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | awk '$4=="0A"{print $2, $10}'; echo ---; for p in /proc/[0-9]*; do n=$(tr '\0' ' ' < $p/cmdline 2>/dev/null | cut -c1-40); for s in $p/fd/*; do l=$(readlink $s 2>/dev/null); case "$l" in socket:*) echo "${l#socket:[}" "${p#/proc/}" "$n";; esac; done; done 2>/dev/null`

func containerListeners(ctx context.Context, container string) []proto.Service {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "exec", container, "sh", "-c", containerListenScript).Output()
	if err != nil {
		return nil
	}
	return parseContainerListeners(string(out))
}

func parseContainerListeners(out string) []proto.Service {
	socks, procs, _ := strings.Cut(out, "---\n")
	byInode := map[string]string{}
	for _, line := range strings.Split(procs, "\n") {
		f := strings.SplitN(strings.TrimSpace(line), " ", 3)
		if len(f) >= 2 {
			inode := strings.TrimSuffix(f[0], "]")
			name := ""
			if len(f) == 3 {
				name = strings.Fields(f[2])[0]
				if i := strings.LastIndex(name, "/"); i >= 0 {
					name = name[i+1:]
				}
			}
			pid, _ := strconv.Atoi(f[1])
			byInode[inode] = name + "\x00" + strconv.Itoa(pid)
		}
	}
	var svcs []proto.Service
	seen := map[int]bool{}
	for _, line := range strings.Split(socks, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		addr := f[0]
		i := strings.LastIndex(addr, ":")
		if i < 0 {
			continue
		}
		port64, err := strconv.ParseInt(addr[i+1:], 16, 32)
		if err != nil || seen[int(port64)] {
			continue
		}
		seen[int(port64)] = true
		s := proto.Service{Port: int(port64)}
		if v, ok := byInode[f[1]]; ok {
			name, pid, _ := strings.Cut(v, "\x00")
			s.Proc = name
			s.PID, _ = strconv.Atoi(pid)
		}
		svcs = append(svcs, s)
	}
	return svcs
}

// allContainerPorts maps host ports to the container that publishes them,
// for every running container: the name is what a port owned by
// docker-proxy really is.
func allContainerPorts(ctx context.Context) map[int]string {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "ps", "--format", "{{.Names}}").Output()
	if err != nil {
		return nil
	}
	owners := map[int]string{}
	for _, name := range strings.Fields(string(out)) {
		for _, hp := range dockerPorts(ctx, name) {
			owners[hp] = name
		}
	}
	return owners
}

// dockerPorts reads `docker port NAME`: "4000/tcp -> 127.0.0.1:32778".
func dockerPorts(ctx context.Context, container string) map[int]int {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "port", container).Output()
	if err != nil {
		return nil
	}
	return parseDockerPorts(string(out))
}

func parseDockerPorts(out string) map[int]int {
	m := map[int]int{}
	for _, line := range strings.Split(out, "\n") {
		left, right, ok := strings.Cut(line, "->")
		if !ok {
			continue
		}
		port, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(left), "/tcp"))
		hp := strings.TrimSpace(right)
		if i := strings.LastIndex(hp, ":"); i >= 0 {
			hostPort, _ := strconv.Atoi(hp[i+1:])
			if port > 0 && hostPort > 0 {
				m[port] = hostPort
			}
		}
	}
	return m
}

// tunnelProcesses finds processes that look like tunnels, from a `ps`
// listing: ssh with -L/-R/-D, ngrok, cloudflared, egdir-remote tunnel.
var tunnelRE = regexp.MustCompile(`(^|/| )(ssh .*\s-[LRD]\s?\S+|ngrok\b.*|cloudflared\b.*|egdir-remote tunnel.*|autossh .*|bore .*|tailscale serve.*)`)

func tunnelProcesses(ctx context.Context) []proto.Tunnel {
	out, err := exec.CommandContext(ctx, "ps", "-eo", "pid=,args=").Output()
	if err != nil {
		return nil
	}
	return parseTunnels(string(out))
}

func parseTunnels(out string) []proto.Tunnel {
	var ts []proto.Tunnel
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		pid, args, ok := strings.Cut(line, " ")
		if !ok || !tunnelRE.MatchString(args) || strings.Contains(args, "ControlMaster") || strings.Contains(args, "[mux]") {
			continue
		}
		// Show the tunnel itself, not a shell wrapper around it.
		if i := tunnelRE.FindStringIndex(args); i != nil {
			args = strings.TrimLeft(args[i[0]:], "/ ")
		}
		t := proto.Tunnel{Command: args}
		t.PID, _ = strconv.Atoi(pid)
		t.Ports = portsIn(args)
		if len(args) > 70 {
			t.Command = args[:67] + "…"
		}
		ts = append(ts, t)
	}
	return ts
}

var portRE = regexp.MustCompile(`(?:^|[\s:=])(\d{2,5})(?:[:\s]|$)`)

// portsIn lists the port numbers mentioned in a command line.
func portsIn(args string) []int {
	var ports []int
	for _, m := range portRE.FindAllStringSubmatch(args, -1) {
		if p, err := strconv.Atoi(m[1]); err == nil && p > 0 && p < 65536 {
			ports = append(ports, p)
		}
	}
	return ports
}

// worktreeOf reports the main checkout a directory is a linked worktree of,
// or "" when it is the main checkout (or not a worktree at all).
func worktreeOf(ctx context.Context, dir string) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "worktree", "list", "--porcelain").Output()
	if err != nil {
		return ""
	}
	first := ""
	for _, line := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(line, "worktree "); ok {
			first = rest
			break
		}
	}
	if first == "" || strings.TrimSuffix(first, "/") == strings.TrimSuffix(dir, "/") {
		return ""
	}
	return first
}
