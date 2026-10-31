package supervisor

import (
	"testing"
	"time"

	"github.com/nornscode/egdir/internal/proto"
)

func TestParseMachineCounters(t *testing.T) {
	busy, total := parseProcStat("cpu  100 0 50 800 50 0 0 0 0 0\ncpu0 1 2 3 4\n")
	if busy != 150 || total != 1000 {
		t.Fatalf("procstat %d/%d", busy, total)
	}
	rx, tx := parseNetDev("Inter-|\n face |\n    lo: 500 1 0 0 0 0 0 0 500 1 0 0 0 0 0 0\n  wlo1: 4254186603 13181307 0 0 0 0 0 0 115887453 414916 0 5 0 0 0 0\n")
	if rx != 4254186603 || tx != 115887453 {
		t.Fatalf("netdev %d %d", rx, tx)
	}
	r, w := parseDiskstats(" 259 0 nvme0n1 233196 46908 7136640 28204 525092 658228 56901914 698374 0 0 0 0 0 0 0 0\n 259 1 nvme0n1p1 1 1 100 1 1 1 100 1 0 0 0\n   8 0 sda 1 1 10 1 1 1 20 1 0 0 0\n   8 1 sda1 1 1 10 1 1 1 20 1 0 0 0\n")
	if r != (7136640+10)*512 || w != (56901914+20)*512 {
		t.Fatalf("diskstats %d %d", r, w)
	}
	if got := parseVMStat("Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free: 10.\nPages active: 100.\nPages wired down: 50.\nPages occupied by compressor: 25.\n"); got != 175*16384 {
		t.Fatalf("vm_stat %d", got)
	}
	if got := parseTopCPU("Processes: 800\nCPU usage: 9.13% user, 12.98% sys, 77.88% idle \n"); got < 22.1 || got > 22.2 {
		t.Fatalf("top %v", got)
	}
	rx, tx = parseNetstat("Name Mtu Network Address Ipkts Ierrs Ibytes Opkts Oerrs Obytes Coll\nlo0 16384 <Link#1> 1 0 999 1 0 999 0\nen0 1500 <Link#4> aa:bb 1 0 6000 1 0 4000 0\nen0 1500 10.0.0/24 10.0.0.5 1 - 6000 1 - 4000 -\n")
	if rx != 6000 || tx != 4000 {
		t.Fatalf("netstat %d %d", rx, tx)
	}
	var m proto.Machine
	t0 := time.Now()
	rates(&m, counters{busy: 100, total: 1000, rx: 1000, at: t0}, counters{busy: 150, total: 1100, rx: 3000, write: 2048, at: t0.Add(2 * time.Second)})
	if m.CPU != 50 || m.NetRx != 1000 || m.DiskWrite != 1024 {
		t.Fatalf("rates %+v", m)
	}
}
