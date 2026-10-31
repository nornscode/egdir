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

// counters are the cumulative values a rate is made from between two polls:
// cpu ticks, bytes over the network, bytes to and from disk.
type counters struct {
	busy, total uint64 // cpu ticks; total 0 when the OS gave a percentage directly
	rx, tx      uint64
	read, write uint64
	at          time.Time
}

// readMachine reads the box's stats: /proc on Linux, sysctl and friends on
// macOS. The rates in the result are filled in by rates() from two readings.
func readMachine(ctx context.Context, projects string) (proto.Machine, counters) {
	var m proto.Machine
	var c counters
	c.at = time.Now()
	switch runtime.GOOS {
	case "linux":
		readLinux(&m, &c)
	case "darwin":
		readDarwin(ctx, &m, &c)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(projects, &st); err == nil {
		m.DiskTotal = st.Blocks * uint64(st.Bsize)
		m.DiskUsed = (st.Blocks - st.Bavail) * uint64(st.Bsize)
	}
	m.OS = runtime.GOOS
	return m, c
}

// rates fills the per-second fields of m from two readings.
func rates(m *proto.Machine, prev, cur counters) {
	if prev.at.IsZero() {
		return
	}
	dt := cur.at.Sub(prev.at).Seconds()
	if dt <= 0 {
		return
	}
	if cur.total > prev.total {
		m.CPU = float64(cur.busy-prev.busy) / float64(cur.total-prev.total) * 100
	}
	per := func(now, then uint64) uint64 {
		if now <= then {
			return 0
		}
		return uint64(float64(now-then) / dt)
	}
	m.NetRx, m.NetTx = per(cur.rx, prev.rx), per(cur.tx, prev.tx)
	m.DiskRead, m.DiskWrite = per(cur.read, prev.read), per(cur.write, prev.write)
}

func readLinux(m *proto.Machine, c *counters) {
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
	if b, err := os.ReadFile("/proc/stat"); err == nil {
		c.busy, c.total = parseProcStat(string(b))
	}
	if b, err := os.ReadFile("/proc/net/dev"); err == nil {
		c.rx, c.tx = parseNetDev(string(b))
	}
	if b, err := os.ReadFile("/proc/diskstats"); err == nil {
		c.read, c.write = parseDiskstats(string(b))
	}
}

// parseProcStat returns busy and total ticks from the "cpu" line.
func parseProcStat(s string) (busy, total uint64) {
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || f[0] != "cpu" {
			continue
		}
		var vals []uint64
		for _, x := range f[1:] {
			v, _ := strconv.ParseUint(x, 10, 64)
			vals = append(vals, v)
		}
		for _, v := range vals {
			total += v
		}
		idle := vals[3]
		if len(vals) > 4 {
			idle += vals[4] // iowait
		}
		return total - idle, total
	}
	return 0, 0
}

// parseNetDev sums received and sent bytes over every interface but loopback.
func parseNetDev(s string) (rx, tx uint64) {
	for _, line := range strings.Split(s, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		f := strings.Fields(rest)
		if name == "lo" || len(f) < 9 || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "br-") || name == "docker0" {
			continue
		}
		r, _ := strconv.ParseUint(f[0], 10, 64)
		t, _ := strconv.ParseUint(f[8], 10, 64)
		rx += r
		tx += t
	}
	return
}

// parseDiskstats sums bytes read and written over whole disks (not partitions).
func parseDiskstats(s string) (read, write uint64) {
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 {
			continue
		}
		name := f[2]
		whole := (strings.HasPrefix(name, "sd") || strings.HasPrefix(name, "vd") || strings.HasPrefix(name, "xvd")) && !strings.ContainsAny(name[len(name)-1:], "0123456789") ||
			strings.HasPrefix(name, "nvme") && !strings.Contains(name, "p")
		if !whole {
			continue
		}
		r, _ := strconv.ParseUint(f[5], 10, 64)
		w, _ := strconv.ParseUint(f[9], 10, 64)
		read += r * 512
		write += w * 512
	}
	return
}

// readDarwin uses the tools macOS ships: sysctl, vm_stat, top, netstat, ps.
func readDarwin(ctx context.Context, m *proto.Machine, c *counters) {
	run := func(name string, args ...string) string {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		out, err := exec.CommandContext(cctx, name, args...).Output()
		if err != nil {
			return ""
		}
		return string(out)
	}
	if f := strings.Fields(strings.Trim(run("sysctl", "-n", "vm.loadavg"), "{} \n")); len(f) > 0 {
		m.Load1, _ = strconv.ParseFloat(f[0], 64)
	}
	m.MemTotal, _ = strconv.ParseUint(strings.TrimSpace(run("sysctl", "-n", "hw.memsize")), 10, 64)
	m.MemUsed = parseVMStat(run("vm_stat"))
	if _, after, ok := strings.Cut(run("sysctl", "-n", "kern.boottime"), "sec = "); ok {
		secs, _ := strconv.ParseInt(strings.TrimSpace(strings.SplitN(after, ",", 2)[0]), 10, 64)
		if secs > 0 {
			m.Uptime = time.Since(time.Unix(secs, 0)).Truncate(time.Second)
		}
	}
	m.CPU = parseTopCPU(run("top", "-l", "1", "-n", "0", "-s", "0"))
	c.rx, c.tx = parseNetstat(run("netstat", "-ib"))
	if out := run("ps", "-ax", "-o", "pid="); out != "" {
		m.Procs = strings.Count(out, "\n")
	}
}

// parseVMStat returns bytes in use: active, wired, and compressed pages.
func parseVMStat(s string) uint64 {
	page := uint64(4096)
	var used uint64
	for _, line := range strings.Split(s, "\n") {
		if _, after, ok := strings.Cut(line, "page size of "); ok {
			page, _ = strconv.ParseUint(strings.Fields(after)[0], 10, 64)
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		n, _ := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(v), "."), 10, 64)
		switch strings.TrimSpace(k) {
		case "Pages active", "Pages wired down", "Pages occupied by compressor":
			used += n
		}
	}
	return used * page
}

// parseTopCPU reads "CPU usage: 9.13% user, 12.98% sys, 77.88% idle" as percent busy.
func parseTopCPU(s string) float64 {
	for _, line := range strings.Split(s, "\n") {
		if !strings.HasPrefix(line, "CPU usage:") {
			continue
		}
		for _, part := range strings.Split(strings.TrimPrefix(line, "CPU usage:"), ",") {
			f := strings.Fields(part)
			if len(f) == 2 && f[1] == "idle" {
				idle, err := strconv.ParseFloat(strings.TrimSuffix(f[0], "%"), 64)
				if err == nil {
					return 100 - idle
				}
			}
		}
	}
	return 0
}

// parseNetstat sums Ibytes and Obytes over the link rows of `netstat -ib`, but loopback.
func parseNetstat(s string) (rx, tx uint64) {
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 || f[0] == "lo0" || !strings.HasPrefix(f[2], "<Link") {
			continue
		}
		r, _ := strconv.ParseUint(f[6], 10, 64)
		t, _ := strconv.ParseUint(f[9], 10, 64)
		rx += r
		tx += t
	}
	return
}
