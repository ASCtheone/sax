package cmmonitor

import (
	"errors"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	l := newLimiter(5 * time.Minute)
	die := func(c string) Alert { a := newAlert(KindDie, t0, "die", "x"); a.Container = c; return a }
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

	if _, ok := l.admit(die("a"), at(0)); !ok {
		t.Fatal("first alert held")
	}
	for i := 1; i <= 3; i++ {
		if _, ok := l.admit(die("a"), at(i)); ok {
			t.Fatalf("repeat %d sent", i)
		}
	}
	if _, ok := l.admit(die("b"), at(5)); !ok {
		t.Fatal("other container held")
	}
	if out := l.flush(at(60)); len(out) != 0 {
		t.Fatalf("flush before cooldown: %v", out)
	}
	out := l.flush(at(301))
	if len(out) != 1 || out[0].Container != "a" || out[0].Suppressed != 2 {
		t.Fatalf("flush = %+v", out)
	}
	// after the summary, a new cooldown starts
	if _, ok := l.admit(die("a"), at(400)); ok {
		t.Fatal("sent inside the new cooldown")
	}
	a, ok := l.admit(die("a"), at(700))
	if !ok || a.Suppressed != 1 {
		t.Fatalf("after cooldown: %+v %v", a, ok)
	}
	// quiet keys are forgotten
	l.flush(at(2000))
	if len(l.entries) != 0 {
		t.Fatalf("entries left: %v", l.entries)
	}
}

func TestLimiterOff(t *testing.T) {
	l := newLimiter(0)
	for i := 0; i < 3; i++ {
		if _, ok := l.admit(newAlert(KindDie, t0, "", ""), t0); !ok {
			t.Fatal("held with no cooldown")
		}
	}
}

func TestPingState(t *testing.T) {
	down := errors.New("connection refused")
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }
	steps := []struct {
		err  error
		sec  int
		want Kind
	}{
		{nil, 0, ""},
		{down, 5, ""},
		{down, 20, ""},
		{nil, 25, ""}, // back before the threshold: nothing
		{down, 30, ""},
		{down, 60, KindEngineDown},
		{down, 90, ""}, // once per outage
		{nil, 95, KindEngineUp},
		{nil, 100, ""},
	}
	var st pingState
	for _, s := range steps {
		next, a := st.observe(s.err, at(s.sec), 30*time.Second)
		st = next
		got := Kind("")
		if a != nil {
			got = a.Kind
		}
		if got != s.want {
			t.Fatalf("at %ds: %q, want %q", s.sec, got, s.want)
		}
	}
}

func TestDiskState(t *testing.T) {
	limits := DiskLimits{MinPercent: 10, MinFree: 5 << 30}
	gib := uint64(1 << 30)
	steps := []struct {
		free, total uint64
		want        Kind
	}{
		{50 * gib, 100 * gib, ""},
		{9 * gib, 100 * gib, KindDiskLow}, // under 10%
		{8 * gib, 100 * gib, ""},
		{20 * gib, 100 * gib, KindDiskOK},
		{4 * gib, 20 * gib, KindDiskLow}, // 20% but under 5 GiB
		{6 * gib, 20 * gib, KindDiskOK},
	}
	var st diskState
	for i, s := range steps {
		next, a := st.observe(DiskUsage{Path: "/var/lib/sax", Free: s.free, Total: s.total}, limits, t0)
		st = next
		got := Kind("")
		if a != nil {
			got = a.Kind
		}
		if got != s.want {
			t.Fatalf("step %d: %q, want %q", i, got, s.want)
		}
	}
	if low, _ := (DiskLimits{}).low(DiskUsage{Free: 0, Total: 10}); low {
		t.Fatal("no limits but low")
	}
	if (DiskUsage{}).FreePercent() != 0 {
		t.Fatal("percent of nothing")
	}
}

func TestHumanBytes(t *testing.T) {
	for n, want := range map[uint64]string{512: "512 B", 1536: "1.5 KiB", 5 << 30: "5.0 GiB"} {
		if got := humanBytes(n); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
}

func TestStatDisk(t *testing.T) {
	d, err := StatDisk(t.TempDir())
	if err != nil || d.Total == 0 || d.Free > d.Total {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := StatDisk("/no/such/dir/sax"); err == nil {
		t.Fatal("missing path accepted")
	}
}
