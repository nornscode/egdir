package supervisor

import (
	"context"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nornscode/egdir/internal/proto"
)

// procTable is one `ps` listing: pid -> (ppid, %cpu, rss bytes, seconds up).
type procRow struct {
	ppid int
	cpu  float64
	rss  uint64
	up   int64
}

func readProcs(ctx context.Context) map[int]procRow {
	if runtime.GOOS != "linux" {
		return nil
	}
	out, err := exec.CommandContext(ctx, "ps", "-eo", "pid=,ppid=,pcpu=,rss=,etimes=").Output()
	if err != nil {
		return nil
	}
	return parseProcs(string(out))
}

func parseProcs(out string) map[int]procRow {
	rows := map[int]procRow{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 5 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		ppid, _ := strconv.Atoi(f[1])
		cpu, _ := strconv.ParseFloat(f[2], 64)
		rss, _ := strconv.ParseUint(f[3], 10, 64)
		up, _ := strconv.ParseInt(f[4], 10, 64)
		rows[pid] = procRow{ppid: ppid, cpu: cpu, rss: rss * 1024, up: up}
	}
	return rows
}

// treeStats sums the process tree rooted at pid: the agent and everything it spawned.
func treeStats(rows map[int]procRow, pid int) *proto.ProcStats {
	root, ok := rows[pid]
	if !ok {
		return nil
	}
	children := map[int][]int{}
	for p, r := range rows {
		children[r.ppid] = append(children[r.ppid], p)
	}
	ps := &proto.ProcStats{PID: pid, Up: time.Duration(root.up) * time.Second}
	stack := []int{pid}
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		r := rows[p]
		ps.CPU += r.cpu
		ps.RSS += r.rss
		ps.Count++
		stack = append(stack, children[p]...)
	}
	return ps
}

// treePIDs is the set of pids in the tree rooted at pid.
func treePIDs(rows map[int]procRow, pid int) map[int]bool {
	children := map[int][]int{}
	for p, r := range rows {
		children[r.ppid] = append(children[r.ppid], p)
	}
	set := map[int]bool{}
	stack := []int{pid}
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if set[p] {
			continue
		}
		set[p] = true
		stack = append(stack, children[p]...)
	}
	return set
}

// gitStats reads the branch and the number of changed tracked files of a checkout.
func gitStats(ctx context.Context, dir string) *proto.GitStats {
	if dir == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	branch, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return nil
	}
	g := &proto.GitStats{Branch: strings.TrimSpace(string(branch))}
	if out, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain", "--untracked-files=no").Output(); err == nil {
		g.Changed = strings.Count(string(out), "\n")
	}
	return g
}

// containerStats reads docker stats for the running workspace containers.
func containerStats(ctx context.Context) map[string]proto.ContainerStats {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "stats", "--no-stream", "--format", "{{.Name}}|||{{.CPUPerc}}|||{{.MemUsage}}").Output()
	if err != nil {
		return nil
	}
	return parseContainerStats(string(out))
}

func parseContainerStats(out string) map[string]proto.ContainerStats {
	stats := map[string]proto.ContainerStats{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "|||")
		if len(f) != 3 {
			continue
		}
		cpu, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(f[1]), "%"), 64)
		mem, _, _ := strings.Cut(f[2], "/")
		stats[strings.TrimSpace(f[0])] = proto.ContainerStats{CPU: cpu, Mem: strings.TrimSpace(mem)}
	}
	return stats
}
