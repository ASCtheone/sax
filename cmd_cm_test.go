//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"testing"

	"github.com/asc/sax/internal/machine"
)

func TestParseMachineStart(t *testing.T) {
	base := machine.Config{CPUs: 2, MemMiB: 4096, DiskGiB: 64, ShareHome: true}
	tests := []struct {
		args     []string
		wantName string
		want     machine.Config
		wantErr  bool
	}{
		{args: nil, wantName: "default", want: base},
		{args: []string{"dev"}, wantName: "dev", want: base},
		{args: []string{"dev", "--cpus", "4", "--mem", "8192"}, wantName: "dev",
			want: machine.Config{CPUs: 4, MemMiB: 8192, DiskGiB: 64, ShareHome: true}},
		{args: []string{"--disk", "100", "--no-home"}, wantName: "default",
			want: machine.Config{CPUs: 2, MemMiB: 4096, DiskGiB: 100, ShareHome: false}},
		{args: []string{"--cpus", "x"}, wantErr: true},
		{args: []string{"a", "b"}, wantErr: true},
		{args: []string{"--bogus"}, wantErr: true},
	}
	for _, tt := range tests {
		name, cfg, err := parseMachineStart(tt.args, base)
		if (err != nil) != tt.wantErr {
			t.Fatalf("parseMachineStart(%v) err = %v, wantErr %v", tt.args, err, tt.wantErr)
		}
		if err == nil && (name != tt.wantName || cfg != tt.want) {
			t.Fatalf("parseMachineStart(%v) = %q %+v, want %q %+v", tt.args, name, cfg, tt.wantName, tt.want)
		}
	}
}

func TestSplitMachineName(t *testing.T) {
	tests := []struct {
		args     []string
		wantName string
		wantRest []string
	}{
		{nil, "default", nil},
		{[]string{"dev"}, "dev", nil},
		{[]string{"--", "ls", "-l"}, "default", []string{"ls", "-l"}},
		{[]string{"dev", "--", "ls"}, "dev", []string{"ls"}},
		{[]string{"-f"}, "default", []string{"-f"}},
		{[]string{"dev", "-f"}, "dev", []string{"-f"}},
	}
	for _, tt := range tests {
		name, rest := splitMachineName(tt.args)
		if name != tt.wantName || len(rest) != len(tt.wantRest) {
			t.Fatalf("splitMachineName(%v) = %q %v, want %q %v", tt.args, name, rest, tt.wantName, tt.wantRest)
		}
		for i := range rest {
			if rest[i] != tt.wantRest[i] {
				t.Fatalf("splitMachineName(%v) rest = %v, want %v", tt.args, rest, tt.wantRest)
			}
		}
	}
}

func TestHumanBytes(t *testing.T) {
	tests := map[int64]string{0: "0 B", 1023: "1023 B", 1536: "1.5 KiB", 43 << 20: "43.0 MiB", 64 << 30: "64.0 GiB"}
	for in, want := range tests {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}
