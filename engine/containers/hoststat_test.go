package containers

import (
	"testing"
)

const procStat = `cpu  100 20 30 400 5 6 7 8 0 0
cpu0 50 10 15 200 2 3 3 4 0 0
cpu1 50 10 15 200 3 3 4 4 0 0
intr 12345
ctxt 999
`

func TestParseProcStat(t *testing.T) {
	sys, cpus, err := parseProcStat([]byte(procStat))
	// user..softirq = 100+20+30+400+5+6+7 = 568 ticks at 100 Hz
	if err != nil || sys != 568*10_000_000 || cpus != 2 {
		t.Fatalf("got %d %d %v", sys, cpus, err)
	}
	for _, bad := range []string{"", "intr 1\n", "cpu  1 2\n", "cpu  a 1 2 3 4 5 6\n"} {
		if _, _, err := parseProcStat([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestParseMemTotal(t *testing.T) {
	got, err := parseMemTotal([]byte("MemTotal:        4028500 kB\nMemFree:  10 kB\n"))
	if err != nil || got != 4028500*1024 {
		t.Fatalf("got %d %v", got, err)
	}
	if _, err := parseMemTotal([]byte("MemFree: 10 kB\n")); err == nil {
		t.Fatal("missing MemTotal accepted")
	}
}

const netDev = `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo:     100       2    0    0    0     0          0         0      100       2    0    0    0     0       0          0
  eth0:    1500      12    1    2    0     0          0         0      700       9    3    4    0     0       0          0
`

func TestParseNetDev(t *testing.T) {
	got, err := parseNetDev([]byte(netDev))
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v %v", got, err)
	}
	e := got["eth0"]
	if e.RxBytes != 1500 || e.RxPackets != 12 || e.RxErrors != 1 || e.RxDropped != 2 ||
		e.TxBytes != 700 || e.TxPackets != 9 || e.TxErrors != 3 || e.TxDropped != 4 {
		t.Fatalf("eth0 = %+v", e)
	}
	if _, err := parseNetDev([]byte(netDev + "  eth1: 1 2\n")); err == nil {
		t.Fatal("short row accepted")
	}
}
