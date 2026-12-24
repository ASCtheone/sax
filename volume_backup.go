//go:build !sax_core && !sax_vm

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/asc/sax/internal/volbackup"
)

// Volume backup and restore, shared by sax cm volume and sax cmm.

// volumeEngine is the volume archive client for a machine's engine; tests
// point it at a fake engine.
var volumeEngine = func(machineName string) (volbackup.Client, error) {
	c, err := cmmConnect(machineName)
	if err != nil {
		return volbackup.Client{}, err
	}
	return volbackup.Client{Dial: c.Dialer()}, nil
}

// backupRequest is one volume to back up into a file ("-": stdout).
type backupRequest struct {
	volume, file string
	pause        bool
}

// gzipped: everything but a plain .tar file is compressed.
func (b backupRequest) gzipped() bool { return !strings.HasSuffix(b.file, ".tar") }

// backupVolume writes the volume's archive to the file atomically (0600)
// or to stdout, after checking it arrived whole.
func backupVolume(ctx context.Context, c volbackup.Client, b backupRequest, stdout io.Writer) (volbackup.Summary, error) {
	o := volbackup.ExportOptions{Pause: b.pause, Gzip: b.gzipped()}
	if b.file == "-" {
		return c.Export(ctx, b.volume, o, stdout)
	}
	var sum volbackup.Summary
	err := volbackup.WriteFileAtomic(b.file, func(w io.Writer) error {
		var err error
		sum, err = c.Export(ctx, b.volume, o, w)
		return err
	})
	return sum, err
}

// restoreVolume fills the volume from the file ("-": stdin).
func restoreVolume(ctx context.Context, c volbackup.Client, volume, file string, replace bool, stdin io.Reader) (volbackup.Report, error) {
	r := stdin
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			return volbackup.Report{}, fmt.Errorf("restore volume %s: %w", volume, err)
		}
		defer f.Close()
		r = f
	}
	return c.Import(ctx, volume, replace, r)
}

// describeBackup is the line a finished backup prints.
func describeBackup(volume, file string, s volbackup.Summary) string {
	return fmt.Sprintf("backed up volume %s to %s (%d entries, %d bytes, sha256 %s)", volume, file, s.Entries, s.Bytes, s.SHA256)
}

// describeRestore is the line a finished restore prints.
func describeRestore(volume string, r volbackup.Report) string {
	s := fmt.Sprintf("restored %d entries into volume %s", r.Entries, volume)
	if r.Skipped > 0 {
		s += fmt.Sprintf(" (%d devices or FIFOs skipped)", r.Skipped)
	}
	return s
}
