package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/store"
)

// backupCmd is sax k backup FILE: a consistent copy of the running
// server's store, fetched with the admin's kubeconfig.
func backupCmd(ctx context.Context, args []string, e Env) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	kcFlag := fs.String("kubeconfig", "", "")
	if err := fs.Parse(args); err != nil {
		return usageError{err}
	}
	if fs.NArg() != 1 {
		return usageError{fmt.Errorf("give the file to write the backup to")}
	}
	file := fs.Arg(0)
	conf, err := clientcmd.BuildConfigFromFlags("", statusKubeconfig(*kcFlag, e))
	if err != nil {
		return fmt.Errorf("no kubeconfig (the admin's, from sax k kubeconfig): %w", err)
	}
	client, err := rest.HTTPClientFor(conf)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(conf.Host, "/")+apiserver.BackupPath, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("the server refused: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".sax-k-backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, resp.Body)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write the backup: %w", err)
	}
	rev, err := store.Check(tmp.Name())
	if err != nil {
		return fmt.Errorf("the backup is damaged: %w", err)
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "backed up the store at revision %d to %s (%d bytes)\n", rev, file, n)
	return nil
}

// restoreCmd is sax k restore FILE: the store in the data directory
// replaced by a backup, with the server stopped.
func restoreCmd(args []string, e Env) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	dir := fs.String("data-dir", e.DataDir, "")
	if err := fs.Parse(args); err != nil {
		return usageError{err}
	}
	if fs.NArg() != 1 {
		return usageError{fmt.Errorf("give the backup file to restore")}
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return err
	}
	kept, rev, err := store.Restore(fs.Arg(0), filepath.Join(*dir, storeFile))
	if err != nil {
		return err
	}
	raftKept, err := resetRaft(*dir)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.Out, "restored %s: the store is at revision %d", fs.Arg(0), rev)
	if kept != "" {
		fmt.Fprintf(e.Out, "; the one it replaced is %s", kept)
	}
	fmt.Fprintln(e.Out, "\nstart the server again; clients and agents relist")
	if raftKept != "" {
		fmt.Fprintf(e.Out, "this server is now a control plane of one (its Raft log was %s): other control-plane servers join it again\n", raftKept)
	}
	return nil
}

// resetRaft sets a restored server's Raft log aside, so that it starts a
// new control plane of one from the restored store, as etcd's restore
// does; it is where the log went ("" if there was none).
func resetRaft(dir string) (string, error) {
	rd := filepath.Join(dir, raftDir)
	for _, f := range []string{raftJoinFile, raftClusterFile} { // a new cluster
		if err := os.Remove(filepath.Join(rd, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	log := filepath.Join(rd, "raft.db")
	if _, err := os.Stat(log); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	kept := fmt.Sprintf("%s.before-restore-%d", log, time.Now().Unix())
	if err := os.Rename(log, kept); err != nil {
		return "", err
	}
	return kept, nil
}
