package supervisor

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nornscode/egdir/internal/proto"
)

// Machine stats come from /proc on Linux. Elsewhere only disk is known.
func readMachine(projects string) proto.Machine {
	var m proto.Machine
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			m.Load1, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	if f, err := os.Open("/proc/meminfo"); err == nil {
		var total, avail uint64
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) < 2 {
				continue
			}
			v, _ := strconv.ParseUint(fields[1], 10, 64)
			switch fields[0] {
			case "MemTotal:":
				total = v * 1024
			case "MemAvailable:":
				avail = v * 1024
			}
		}
		f.Close()
		m.MemTotal, m.MemUsed = total, total-avail
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			secs, _ := strconv.ParseFloat(f[0], 64)
			m.Uptime = time.Duration(secs) * time.Second
		}
	}
	if entries, err := os.ReadDir("/proc"); err == nil {
		for _, e := range entries {
			if n := e.Name(); n[0] >= '0' && n[0] <= '9' {
				m.Procs++
			}
		}
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(projects, &st); err == nil {
		m.DiskTotal = st.Blocks * uint64(st.Bsize)
		m.DiskUsed = (st.Blocks - st.Bavail) * uint64(st.Bsize)
	}
	m.OS = runtime.GOOS
	return m
}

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
