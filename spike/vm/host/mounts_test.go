//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseMount(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		in      string
		want    mountSpec
		wantErr bool
	}{
		{in: dir, want: mountSpec{Host: dir, Guest: dir}},
		{in: dir + ":/test", want: mountSpec{Host: dir, Guest: "/test"}},
		{in: dir + ":/test/", want: mountSpec{Host: dir, Guest: "/test"}},
		{in: dir + ":ro", want: mountSpec{Host: dir, Guest: dir, ReadOnly: true}},
		{in: dir + ":/data:ro", want: mountSpec{Host: dir, Guest: "/data", ReadOnly: true}},
		{in: dir + ":/data:rw", want: mountSpec{Host: dir, Guest: "/data"}},
		{in: dir + ":relative", wantErr: true},
		{in: dir + ":/", wantErr: true},
		{in: dir + ":/has space", wantErr: true},
		{in: dir + ":/a,b", wantErr: true},
		{in: dir + ":/a:ro:extra", wantErr: true},
		{in: file + ":/f", wantErr: true},
		{in: filepath.Join(dir, "missing") + ":/m", wantErr: true},
		{in: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := parseMount(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCmdlineArg(t *testing.T) {
	l := mountList{{Host: "/h/a", Guest: "/test"}, {Host: "/h/b", Guest: "/data", ReadOnly: true}}
	if got, want := l.cmdlineArg(), "sax.mnt=ws0=/test,ws1=/data:ro"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := (mountList{}).cmdlineArg(); got != "" {
		t.Fatalf("empty list gave %q", got)
	}
	if got := l.workdir(); got != "/test" {
		t.Fatalf("workdir %q", got)
	}
}
