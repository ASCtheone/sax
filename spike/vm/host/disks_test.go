//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDiskLayout(t *testing.T) {
	tests := []struct {
		name        string
		image, data string
		wantDisks   []diskSpec
		wantCmdline []string
	}{
		{name: "none"},
		{
			name: "image only", image: "/i.erofs",
			wantDisks:   []diskSpec{{Path: "/i.erofs", ReadOnly: true}},
			wantCmdline: []string{"sax.root=vda"},
		},
		{
			name: "data only", data: "/d.img",
			wantDisks:   []diskSpec{{Path: "/d.img"}},
			wantCmdline: []string{"sax.data=vda"},
		},
		{
			name: "image and data", image: "/i.erofs", data: "/d.img",
			wantDisks:   []diskSpec{{Path: "/i.erofs", ReadOnly: true}, {Path: "/d.img"}},
			wantCmdline: []string{"sax.root=vda", "sax.data=vdb"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			disks, cmdline := diskLayout(tt.image, tt.data)
			if !reflect.DeepEqual(disks, tt.wantDisks) {
				t.Errorf("disks = %+v, want %+v", disks, tt.wantDisks)
			}
			if !reflect.DeepEqual(cmdline, tt.wantCmdline) {
				t.Errorf("cmdline = %v, want %v", cmdline, tt.wantCmdline)
			}
		})
	}
}

func TestEnsureDataDiskCreatesSparseFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "data.img")
	const size = 8 << 30
	if err := ensureDataDisk(p, size); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != size {
		t.Fatalf("size = %d, want %d", fi.Size(), size)
	}
}

func TestEnsureDataDiskKeepsExistingContents(t *testing.T) {
	p := filepath.Join(t.TempDir(), "data.img")
	if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureDataDisk(p, 1<<20); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "keep" {
		t.Fatalf("existing disk was modified: %q", b)
	}
}

func TestEnsureDataDiskRefusesDirectory(t *testing.T) {
	if err := ensureDataDisk(t.TempDir(), 1<<20); err == nil {
		t.Fatal("want error for a directory")
	}
}

func TestEnsureDataDiskRejectsBadSize(t *testing.T) {
	if err := ensureDataDisk(filepath.Join(t.TempDir(), "d.img"), 0); err == nil {
		t.Fatal("want error for size 0")
	}
}
