//go:build darwin

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Code-Hex/vz/v4"
)

const defaultDataGiB = 64

// diskSpec is one virtio-blk disk, in guest order (vda, vdb, ...).
type diskSpec struct {
	Path     string
	ReadOnly bool
}

// diskLayout orders the root image (read-only) before the data disk and
// returns the kernel cmdline that tells sax-init which device is which.
func diskLayout(image, data string) ([]diskSpec, []string) {
	var disks []diskSpec
	var cmdline []string
	next := func() string { return "vd" + string(rune('a'+len(disks))) }
	if image != "" {
		cmdline = append(cmdline, "sax.root="+next())
		disks = append(disks, diskSpec{Path: image, ReadOnly: true})
	}
	if data != "" {
		cmdline = append(cmdline, "sax.data="+next())
		disks = append(disks, diskSpec{Path: data})
	}
	return disks, cmdline
}

// ensureDataDisk creates a sparse raw disk of size bytes if path does not
// exist. An existing disk is left untouched (the guest formats it on first
// boot only when it has no ext4 superblock).
func ensureDataDisk(path string, size int64) error {
	if size <= 0 {
		return fmt.Errorf("data disk size must be positive, got %d bytes", size)
	}
	fi, err := os.Stat(path)
	if err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("data disk %s is not a regular file", path)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("stat data disk: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("mkdir for data disk: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create data disk: %w", err)
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		return fmt.Errorf("size data disk: %w", err)
	}
	return f.Close()
}

func addDisks(cfg *vz.VirtualMachineConfiguration, disks []diskSpec) error {
	if len(disks) == 0 {
		return nil
	}
	devs := make([]vz.StorageDeviceConfiguration, 0, len(disks))
	for _, d := range disks {
		att, err := vz.NewDiskImageStorageDeviceAttachment(d.Path, d.ReadOnly)
		if err != nil {
			return fmt.Errorf("disk %s: %w", d.Path, err)
		}
		blk, err := vz.NewVirtioBlockDeviceConfiguration(att)
		if err != nil {
			return fmt.Errorf("virtio-blk %s: %w", d.Path, err)
		}
		devs = append(devs, blk)
	}
	cfg.SetStorageDevicesVirtualMachineConfiguration(devs)
	return nil
}
