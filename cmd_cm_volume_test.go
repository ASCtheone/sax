//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseCMVolume(t *testing.T) {
	now := time.Date(2026, 12, 24, 1, 2, 3, 0, time.UTC)
	for _, tc := range []struct {
		args []string
		want cmVolumeArgs
		err  string
	}{
		{[]string{"backup", "db"}, cmVolumeArgs{cmd: "backup", machine: "default", volume: "db", file: "db-20261224T010203Z.tar.gz"}, ""},
		{[]string{"backup", "db", "-o", "-", "--no-pause", "--machine", "m2"}, cmVolumeArgs{cmd: "backup", machine: "m2", volume: "db", file: "-", noPause: true}, ""},
		{[]string{"backup", "--output", "x.tar", "db"}, cmVolumeArgs{cmd: "backup", machine: "default", volume: "db", file: "x.tar"}, ""},
		{[]string{"restore", "db", "f.tar.gz", "--replace"}, cmVolumeArgs{cmd: "restore", machine: "default", volume: "db", file: "f.tar.gz", replace: true}, ""},
		{[]string{"restore", "db", "-"}, cmVolumeArgs{cmd: "restore", machine: "default", volume: "db", file: "-"}, ""},
		{nil, cmVolumeArgs{}, "backup or restore"},
		{[]string{"ls"}, cmVolumeArgs{}, "unknown command"},
		{[]string{"backup"}, cmVolumeArgs{}, "takes 1"},
		{[]string{"backup", "a", "b"}, cmVolumeArgs{}, "takes 1"},
		{[]string{"restore", "db"}, cmVolumeArgs{}, "takes 2"},
		{[]string{"restore", "db", "f", "--no-pause"}, cmVolumeArgs{}, "not defined"},
	} {
		got, err := parseCMVolume(tc.args, now)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%v: err %v, want %q", tc.args, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%v = %+v, %v; want %+v", tc.args, got, err, tc.want)
		}
	}
}

func TestDoCMVolume(t *testing.T) {
	f := useFakeVolumeEngine(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "db.tar.gz")
	var out, errOut bytes.Buffer
	if code := doCMVolume([]string{"backup", "db", "-o", file}, nil, &out, &errOut); code != 0 || !strings.Contains(out.String(), "backed up volume db to "+file) {
		t.Fatalf("backup: %d %s %s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := doCMVolume([]string{"backup", "db", "-o", "-", "--no-pause"}, nil, &out, &errOut); code != 0 || out.Len() == 0 || !strings.Contains(errOut.String(), "backed up volume db to -") {
		t.Fatalf("backup to stdout: %d %s", code, errOut.String())
	}
	out.Reset()
	if code := doCMVolume([]string{"restore", "--replace", "db2", file}, nil, &out, &errOut); code != 0 || !strings.Contains(out.String(), "restored 2 entries into volume db2") {
		t.Fatalf("restore: %d %s %s", code, out.String(), errOut.String())
	}
	want := []string{"GET db?compress=gzip&pause=1", "GET db?compress=gzip", "PUT db2?replace=1"}
	if got := f.log(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls %v, want %v", got, want)
	}
	if b, _ := os.ReadFile(file); !bytes.Equal(f.got("db2"), b) {
		t.Fatal("restore sent other bytes than the backup")
	}
	errOut.Reset()
	if code := doCMVolume([]string{"backup", "missing"}, nil, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "no such volume") {
		t.Fatalf("missing: %d %s", code, errOut.String())
	}
	if code := doCMVolume([]string{"restore"}, nil, &out, &errOut); code != 2 {
		t.Fatalf("usage: %d", code)
	}
	out.Reset()
	if code := doCMVolume([]string{"help"}, nil, &out, &errOut); code != 0 || !strings.Contains(out.String(), "sax cm volume backup") {
		t.Fatalf("help: %d %s", code, out.String())
	}
}
