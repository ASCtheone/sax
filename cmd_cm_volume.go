//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/asc/sax/internal/machine"
	"github.com/asc/sax/internal/volbackup"
)

const cmVolumeUsage = `usage: sax cm volume backup VOLUME [-o FILE|-] [--no-pause] [--machine NAME]
       sax cm volume restore VOLUME FILE|- [--replace] [--machine NAME]

backup writes the volume's files (owners, modes, symlinks, hard links) as a
tar.gz, or a plain tar when FILE ends in .tar. FILE defaults to
VOLUME-<UTC time>.tar.gz here; it is written through a temporary file,
mode 0600, and only once the whole archive arrived and checked out. The
running containers that mount the volume are paused while it is read
(a crash-consistent copy) and unpaused after, whatever happens;
--no-pause leaves them running.

restore fills the volume from a backup (tar or tar.gz). It refuses a
volume that has data unless --replace, and a volume a running container
mounts: stop those first. A restore that fails leaves the volume as it was.`

// cmVolumeArgs is a parsed sax cm volume command.
type cmVolumeArgs struct {
	cmd, machine, volume, file string
	noPause, replace           bool
}

func parseCMVolume(args []string, now time.Time) (cmVolumeArgs, error) {
	if len(args) == 0 {
		return cmVolumeArgs{}, usageError{errors.New("backup or restore?")}
	}
	a := cmVolumeArgs{cmd: args[0]}
	fs := flag.NewFlagSet(a.cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&a.machine, "machine", machine.DefaultName, "")
	switch a.cmd {
	case "backup":
		fs.StringVar(&a.file, "o", "", "")
		fs.StringVar(&a.file, "output", "", "")
		fs.BoolVar(&a.noPause, "no-pause", false, "")
	case "restore":
		fs.BoolVar(&a.replace, "replace", false, "")
	default:
		return a, usageError{fmt.Errorf("unknown command %q", a.cmd)}
	}
	pos, err := parseInterspersed(fs, args[1:])
	if err != nil {
		return a, err
	}
	want := map[string]int{"backup": 1, "restore": 2}[a.cmd]
	if len(pos) != want {
		return a, usageError{fmt.Errorf("%s takes %d argument(s), got %d", a.cmd, want, len(pos))}
	}
	a.volume = pos[0]
	if a.cmd == "restore" {
		a.file = pos[1]
	} else if a.file == "" {
		a.file = volbackup.FileName(a.volume, now)
	}
	return a, nil
}

func doCMVolume(args []string, stdin io.Reader, out, errOut io.Writer) int {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(out, cmVolumeUsage)
		return 0
	}
	a, err := parseCMVolume(args, time.Now())
	if err != nil {
		fmt.Fprintf(errOut, "sax cm volume: %v\n%s\n", err, cmVolumeUsage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := runCMVolume(ctx, a, stdin, out, errOut); err != nil {
		fmt.Fprintln(errOut, "sax cm volume:", err)
		return 1
	}
	return 0
}

func runCMVolume(ctx context.Context, a cmVolumeArgs, stdin io.Reader, out, errOut io.Writer) error {
	c, err := volumeEngine(a.machine)
	if err != nil {
		return err
	}
	if a.cmd == "restore" {
		rep, err := restoreVolume(ctx, c, a.volume, a.file, a.replace, stdin)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, describeRestore(a.volume, rep))
		return nil
	}
	sum, err := backupVolume(ctx, c, backupRequest{volume: a.volume, file: a.file, pause: !a.noPause}, out)
	if err != nil {
		return err
	}
	report := out
	if a.file == "-" {
		report = errOut // stdout is the archive
	}
	fmt.Fprintln(report, describeBackup(a.volume, a.file, sum))
	return nil
}
