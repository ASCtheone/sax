// Package disk holds guest block-device helpers that are testable off-VM.
package disk

import (
	"errors"
	"fmt"
	"io"
)

// ext4 (and ext2/3) superblock magic 0xEF53, little endian, at byte 1080.
const magicOffset = 1024 + 56

// HasExt4Magic reports whether r starts with an ext2/3/4 superblock.
func HasExt4Magic(r io.ReaderAt) (bool, error) {
	b := make([]byte, 2)
	if _, err := r.ReadAt(b, magicOffset); err != nil {
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		return false, fmt.Errorf("read superblock: %w", err)
	}
	return b[0] == 0x53 && b[1] == 0xEF, nil
}

// DevPath maps a kernel cmdline device name (vda..vdz) to its /dev path.
func DevPath(name string) (string, error) {
	if len(name) != 3 || name[:2] != "vd" || name[2] < 'a' || name[2] > 'z' {
		return "", fmt.Errorf("bad disk name %q (want vda..vdz)", name)
	}
	return "/dev/" + name, nil
}
