//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/volbackup"
)

// defaultKeep is how many backups per volume sax cmm backup keeps.
const defaultKeep = 7

// cmmNow is the backup time; tests fix it.
var cmmNow = time.Now

// backupFlags are sax cmm backup's flags.
type backupFlags struct {
	dir     string
	keep    int
	noPause bool
}

func (b *backupFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&b.dir, "o", "", "")
	fs.StringVar(&b.dir, "output", "", "")
	fs.IntVar(&b.keep, "keep", defaultKeep, "")
	fs.BoolVar(&b.noPause, "no-pause", false, "")
}

// backupDir is where the project's backups go: -o, else backups/ in the
// project directory; absolute either way.
func backupDir(flagDir string, p *types.Project) (string, error) {
	if flagDir == "" {
		return filepath.Join(p.WorkingDir, "backups"), nil
	}
	return filepath.Abs(flagDir)
}

// cmmBackup backs up every named volume of the project into
// DIR/<project>/<volume>-<UTC>.tar.gz and keeps the newest --keep of each.
func cmmBackup(ctx context.Context, g cmmGlobal, fs *flag.FlagSet, args []string, out io.Writer) error {
	var f backupFlags
	f.register(fs)
	if err := parseNoArgs(fs, args); err != nil {
		return err
	}
	if f.keep < 0 {
		return usageError{errors.New("--keep must be 0 (keep all) or more")}
	}
	p, err := cmm.Load(ctx, g.load)
	if err != nil {
		return err
	}
	vols := projectVolumes(p)
	if len(vols) == 0 {
		return fmt.Errorf("project %s has no named volumes to back up", p.Name)
	}
	root, err := backupDir(f.dir, p)
	if err != nil {
		return err
	}
	dir := filepath.Join(root, p.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	c, err := volumeEngine(g.machine)
	if err != nil {
		return err
	}
	now := cmmNow()
	var all error
	for _, v := range vols { // one failure doesn't stop the others
		if err := backupOne(ctx, c, dir, v, now, f, out); err != nil {
			all = errors.Join(all, err)
		}
	}
	return all
}

// backupOne backs up one volume, then prunes its old backups.
func backupOne(ctx context.Context, c volbackup.Client, dir, volume string, now time.Time, f backupFlags, out io.Writer) error {
	file := filepath.Join(dir, volbackup.FileName(volume, now))
	sum, err := backupVolume(ctx, c, backupRequest{volume: volume, file: file, pause: !f.noPause}, out)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, describeBackup(volume, file, sum))
	removed, err := volbackup.Prune(dir, volume, f.keep)
	for _, r := range removed {
		fmt.Fprintln(out, "removed old backup", r)
	}
	return err
}

// projectVolumes are the engine names of the project's named volumes,
// external ones included, sorted.
func projectVolumes(p *types.Project) []string {
	out := make([]string, 0, len(p.Volumes))
	for _, v := range p.Volumes {
		out = append(out, v.Name)
	}
	sort.Strings(out)
	return out
}

// cmmRestore restores one of the project's volumes, named as in the
// compose file (db) or as the engine knows it (shop_db).
func cmmRestore(ctx context.Context, g cmmGlobal, fs *flag.FlagSet, args []string, out io.Writer) error {
	replace := fs.Bool("replace", false, "")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usageError{errors.New("restore takes a VOLUME and a FILE")}
	}
	p, err := cmm.Load(ctx, g.load)
	if err != nil {
		return err
	}
	volume, err := projectVolume(p, pos[0])
	if err != nil {
		return err
	}
	c, err := volumeEngine(g.machine)
	if err != nil {
		return err
	}
	rep, err := restoreVolume(ctx, c, volume, pos[1], *replace, os.Stdin)
	if err != nil && strings.Contains(err.Error(), "in use by running") {
		return fmt.Errorf("%w (sax cmm stop stops the project)", err)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(out, describeRestore(volume, rep))
	return nil
}

// projectVolume resolves a compose volume key or engine name.
func projectVolume(p *types.Project, name string) (string, error) {
	if v, ok := p.Volumes[name]; ok {
		return v.Name, nil
	}
	keys := make([]string, 0, len(p.Volumes))
	for k, v := range p.Volumes {
		if v.Name == name {
			return v.Name, nil
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return "", fmt.Errorf("project %s has no volume %q (its volumes: %s)", p.Name, name, strings.Join(keys, ", "))
}
