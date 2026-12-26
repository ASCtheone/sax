//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/internal/volbackup"
)

const backupCompose = `services:
  web:
    image: nginx
    volumes: [db:/db, ext:/ext]
volumes:
  db: {}
  ext:
    external: true
    name: %s
`

// backupProject writes a compose project whose external volume is ext.
func backupProject(t *testing.T, ext string) string {
	t.Helper()
	dir := t.TempDir()
	body := strings.Replace(backupCompose, "%s", ext, 1)
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fixNow(t *testing.T, at time.Time) {
	t.Helper()
	restore := cmmNow
	t.Cleanup(func() { cmmNow = restore })
	cmmNow = func() time.Time { return at }
}

func TestCMMBackupRotates(t *testing.T) {
	f := useFakeVolumeEngine(t)
	proj := backupProject(t, "shared-data")
	out := t.TempDir()
	start := time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		fixNow(t, start.Add(time.Duration(i)*time.Hour))
		var stdout, stderr bytes.Buffer
		if code := runCMM([]string{"--project-directory", proj, "-p", "shop", "backup", "-o", out, "--keep", "2"}, &stdout, &stderr); code != 0 {
			t.Fatalf("backup %d: %d %s", i, code, stderr.String())
		}
	}
	dir := filepath.Join(out, "shop")
	for _, vol := range []string{"shop_db", "shared-data"} {
		names, _ := volbackup.Backups(dir, vol)
		want := []string{volbackup.FileName(vol, start.Add(time.Hour)), volbackup.FileName(vol, start.Add(2*time.Hour))}
		if !slices.Equal(names, want) {
			t.Errorf("%s backups = %v, want %v", vol, names, want)
		}
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("backup dir mode %v", fi.Mode())
	}
	if calls := f.log(); len(calls) != 6 || calls[0] != "GET shared-data?compress=gzip&pause=1" || calls[1] != "GET shop_db?compress=gzip&pause=1" {
		t.Fatalf("calls %v", calls)
	}
}

func TestCMMBackupDefaultsAndErrors(t *testing.T) {
	f := useFakeVolumeEngine(t)
	fixNow(t, time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC))
	proj := backupProject(t, "missing-ext")
	var stdout, stderr bytes.Buffer
	// one volume fails; the other is still backed up, and it exits 1
	if code := runCMM([]string{"--project-directory", proj, "-p", "shop", "backup", "--no-pause"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "no such volume") {
		t.Fatalf("backup: %d %s", code, stderr.String())
	}
	if names, _ := volbackup.Backups(filepath.Join(proj, "backups", "shop"), "shop_db"); len(names) != 1 {
		t.Fatalf("default dir holds %v", names)
	}
	if calls := f.log(); !slices.Contains(calls, "GET shop_db?compress=gzip") {
		t.Fatalf("calls %v", calls)
	}
	for _, args := range [][]string{{"backup", "--keep", "-1"}, {"backup", "extra"}, {"restore", "db"}} {
		stderr.Reset()
		if code := runCMM(append([]string{"--project-directory", proj}, args...), &stdout, &stderr); code != 2 {
			t.Errorf("%v: %d %s", args, code, stderr.String())
		}
	}
	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, "compose.yaml"), []byte("services:\n  web: {image: nginx}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := runCMM([]string{"--project-directory", empty, "backup"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "no named volumes") {
		t.Fatalf("no volumes: %d %s", code, stderr.String())
	}
}

func TestCMMRestore(t *testing.T) {
	f := useFakeVolumeEngine(t)
	proj := backupProject(t, "shared-data")
	file := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := os.WriteFile(file, []byte("ARCHIVE"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		call string
		code int
		msg  string
	}{
		{[]string{"restore", "db", file}, "PUT shop_db?", 0, "restored 2 entries into volume shop_db"},
		{[]string{"restore", "--replace", "shared-data", file}, "PUT shared-data?replace=1", 0, "into volume shared-data"},
		{[]string{"restore", "nope", file}, "", 1, "its volumes: db, ext"},
		{[]string{"restore", "db", filepath.Join(t.TempDir(), "none")}, "", 1, "no such file"},
	} {
		var stdout, stderr bytes.Buffer
		before := len(f.log())
		code := runCMM(append([]string{"--project-directory", proj, "-p", "shop"}, tc.args...), &stdout, &stderr)
		if code != tc.code || !strings.Contains(stdout.String()+stderr.String(), tc.msg) {
			t.Errorf("%v: %d %s %s", tc.args, code, stdout.String(), stderr.String())
		}
		if calls := f.log(); tc.call != "" && (len(calls) != before+1 || calls[before] != tc.call) {
			t.Errorf("%v: calls %v", tc.args, calls[before:])
		}
	}
	if string(f.got("shop_db")) != "ARCHIVE" {
		t.Fatal("restore sent other bytes")
	}
}

func TestCMMSystemdBackup(t *testing.T) {
	proj := backupProject(t, "shared-data")
	var out, errOut bytes.Buffer
	if code := runCMM([]string{"--project-directory", proj, "-p", "shop", "systemd", "--backup", "DAILY"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	text := out.String()
	for _, want := range []string{
		"# ==> sax-cmm-shop.service <==", "# ==> sax-cmm-shop-backup.service <==", "# ==> sax-cmm-shop-backup.timer <==",
		"ExecStart=", " -p shop backup -o " + filepath.Join(proj, "backups") + " --keep 7\n",
		"OnCalendar=daily\nPersistent=true\nUnit=sax-cmm-shop-backup.service\n", "WantedBy=timers.target",
		// Wants, not Requires: an engine restart must not stop a running
		// backup. A failed run is retried, then alerts through sax-alert@.
		"Wants=sax-engine.service\nAfter=sax-engine.service\n",
		"StartLimitIntervalSec=1h\nStartLimitBurst=4\nOnFailure=sax-alert@%n.service\n",
		"Restart=on-failure\nRestartSec=2min\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("units lack %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Requires=") {
		t.Errorf("a unit Requires the engine:\n%s", text)
	}

	units := t.TempDir()
	out.Reset()
	args := []string{"--project-directory", proj, "-p", "shop", "systemd", "--user", "-o", units,
		"--backup", "Mon *-*-* 03:00 100%", "--backup-dir", "/srv/my backups", "--keep", "3"}
	if code := runCMM(args, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "systemctl --user enable --now sax-cmm-shop sax-cmm-shop-backup.timer") {
		t.Fatalf("hint: %s", out.String())
	}
	svc, _ := os.ReadFile(filepath.Join(units, "sax-cmm-shop-backup.service"))
	timer, _ := os.ReadFile(filepath.Join(units, "sax-cmm-shop-backup.timer"))
	if !strings.Contains(string(svc), `backup -o "/srv/my backups" --keep 3`) || !strings.Contains(string(svc), "Wants=sax-rootless.service") ||
		strings.Contains(string(svc), "Requires=") || strings.Contains(string(svc), "OnFailure=") || !strings.Contains(string(svc), "Restart=on-failure") ||
		!strings.Contains(string(svc), "SAX_ENGINE_SOCK=%t/sax/engine.sock") {
		t.Fatalf("service:\n%s", svc)
	}
	if !strings.Contains(string(timer), "OnCalendar=Mon *-*-* 03:00 100%%\n") {
		t.Fatalf("timer:\n%s", timer)
	}
}

func TestCMMSystemdBackupErrors(t *testing.T) {
	proj := backupProject(t, "shared-data")
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"systemd", "--keep", "3"}, 2},
		{[]string{"systemd", "--backup-dir", "/x"}, 2},
		{[]string{"systemd", "--backup", " "}, 2},
		{[]string{"systemd", "--backup", "daily", "--keep", "-2"}, 2},
		{[]string{"systemd", "--backup", "daily\nExecStart=/bin/evil"}, 1},
		{[]string{"systemd", "--backup", "daily", "--backup-dir", "/x\ny"}, 1},
	} {
		var out, errOut bytes.Buffer
		if code := runCMM(append([]string{"--project-directory", proj}, tc.args...), &out, &errOut); code != tc.code {
			t.Errorf("%q: exit %d, want %d: %s", tc.args, code, tc.code, errOut.String())
		}
	}
	for in, want := range map[string]string{"HOURLY": "hourly", " weekly ": "weekly", "Monthly": "monthly", "*-*-* 04:00:00": "*-*-* 04:00:00"} {
		if got, err := onCalendar(in); err != nil || got != want {
			t.Errorf("onCalendar(%q) = %q, %v", in, got, err)
		}
	}
}
