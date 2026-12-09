package disk

import (
	"bytes"
	"testing"
)

func TestHasExt4Magic(t *testing.T) {
	withMagic := make([]byte, 4096)
	withMagic[1080], withMagic[1081] = 0x53, 0xEF
	tests := []struct {
		name string
		data []byte
		want bool
	}{
		{"ext superblock", withMagic, true},
		{"zeroed", make([]byte, 4096), false},
		{"too short", make([]byte, 100), false},
		{"swapped bytes", func() []byte { b := make([]byte, 4096); b[1080], b[1081] = 0xEF, 0x53; return b }(), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := HasExt4Magic(bytes.NewReader(tt.data))
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("HasExt4Magic = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDevPath(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"vda", "/dev/vda", false},
		{"vdb", "/dev/vdb", false},
		{"", "", true},
		{"../sda", "", true},
		{"sda", "", true},
		{"vd", "", true},
		{"vdab", "", true},
	}
	for _, tt := range tests {
		got, err := DevPath(tt.in)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("DevPath(%q) = %q, %v; want %q, err %v", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}
