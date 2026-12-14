//go:build linux

package agent

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// sysDir is where the VM's sysfs is: /sys until the root switch, then a
// descriptor the agent kept (setSysDir).
var (
	sysMu  sync.Mutex
	sysDir = "/sys"
)

func setSysDir(d string) {
	sysMu.Lock()
	defer sysMu.Unlock()
	sysDir = d
}

func getSysDir() string {
	sysMu.Lock()
	defer sysMu.Unlock()
	return sysDir
}

// onlineAll brings hotplugged CPUs and memory online: the host has just
// resized the VM. Memory normally comes online by itself
// (memhp_default_state), CPUs don't.
func onlineAll() int {
	n, sys := 0, getSysDir()
	for _, f := range []struct{ glob, off, on string }{
		{"devices/system/cpu/cpu[0-9]*/online", "0", "1"},
		{"devices/system/memory/memory[0-9]*/state", "offline", "online"},
	} {
		paths, _ := filepath.Glob(filepath.Join(sys, f.glob))
		for _, p := range paths {
			b, err := os.ReadFile(p)
			if err != nil || strings.TrimSpace(string(b)) != f.off {
				continue
			}
			if os.WriteFile(p, []byte(f.on), 0) == nil {
				n++
			}
		}
	}
	return n
}

// onlineFor keeps bringing new CPUs and memory online for d: a hot-added
// CPU appears some time after the VMM's resize returns.
func onlineFor(d, every time.Duration) {
	for end := time.Now().Add(d); ; {
		onlineAll()
		if time.Now().After(end) {
			return
		}
		time.Sleep(every)
	}
}

const (
	onlineWindow = 3 * time.Second
	vmstat       = "/proc/vmstat"
	oomInterval  = 250 * time.Millisecond
)

// oomKills is the kernel's count of OOM kills since boot, from vmstat.
func oomKills(vmstat string) int64 {
	f, err := os.Open(vmstat)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := bytes.CutPrefix(sc.Bytes(), []byte("oom_kill ")); ok {
			n, _ := strconv.ParseInt(string(bytes.TrimSpace(v)), 10, 64)
			return n
		}
	}
	return 0
}

// watchOOM reports the count in vmstat each time it grows, until stop
// closes. The whole VM is the container, so every OOM kill in it is the
// container's.
func watchOOM(vmstat string, every time.Duration, report func(int64), stop <-chan struct{}) {
	t := time.NewTicker(every)
	defer t.Stop()
	var seen int64
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if n := oomKills(vmstat); n > seen {
				seen = n
				report(n)
			}
		}
	}
}
