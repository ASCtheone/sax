package cli

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/asc/sax/kube/internal/apiserver"
)

// volumeTimeout bounds a volume's backup or restore.
const volumeTimeout = 2 * time.Hour

// volumeCmd is sax k volume backup|restore: a persistent volume's files
// to an archive and back, through its node's agent.
func volumeCmd(ctx context.Context, args []string, e Env) error {
	if len(args) == 0 || (args[0] != "backup" && args[0] != "restore") {
		return usageError{errors.New("sax k volume backup|restore CLAIM|pv/NAME FILE")}
	}
	op := args[0]
	fs := flag.NewFlagSet("volume "+op, flag.ContinueOnError)
	kcFlag := fs.String("kubeconfig", "", "")
	ns := fs.String("n", "default", "")
	fs.StringVar(ns, "namespace", "default", "")
	replace := fs.Bool("replace", false, "")
	if err := fs.Parse(reorderFlags(args[1:])); err != nil {
		return usageError{err}
	}
	if fs.NArg() != 2 {
		return usageError{fmt.Errorf("sax k volume %s CLAIM|pv/NAME FILE (- for std%s)", op, map[string]string{"backup": "out", "restore": "in"}[op])}
	}
	if op == "backup" && *replace {
		return usageError{errors.New("--replace is restore's")}
	}
	conf, err := clientcmd.BuildConfigFromFlags("", statusKubeconfig(*kcFlag, e))
	if err != nil {
		return fmt.Errorf("no kubeconfig (the admin's, from sax k kubeconfig): %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, volumeTimeout)
	defer cancel()
	pv, err := volumeName(ctx, conf, *ns, fs.Arg(0))
	if err != nil {
		return err
	}
	client, err := rest.HTTPClientFor(conf)
	if err != nil {
		return err
	}
	base := strings.TrimSuffix(conf.Host, "/") + apiserver.VolumesPath + "/" + url.PathEscape(pv)
	if op == "backup" {
		return volumeBackup(ctx, client, base, pv, fs.Arg(1), e)
	}
	return volumeRestore(ctx, client, base, pv, fs.Arg(1), *replace, e)
}

// reorderFlags puts flags before the arguments, so they may come after.
func reorderFlags(args []string) []string {
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			rest = append(rest, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-") && a != "-":
			flags = append(flags, a)
			if !strings.Contains(a, "=") && (a == "-n" || a == "--namespace" || a == "-namespace" || a == "--kubeconfig" || a == "-kubeconfig") && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
		default:
			rest = append(rest, a)
		}
	}
	return append(flags, rest...)
}

// volumeName is the persistent volume a claim (in ns) is bound to, or the
// one named pv/NAME.
func volumeName(ctx context.Context, conf *rest.Config, ns, name string) (string, error) {
	if v, ok := strings.CutPrefix(name, "pv/"); ok {
		return v, nil
	}
	name = strings.TrimPrefix(name, "pvc/")
	client, err := kubernetes.NewForConfig(conf)
	if err != nil {
		return "", err
	}
	c, err := client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	if c.Spec.VolumeName == "" {
		return "", fmt.Errorf("claim %s/%s is not bound to a volume yet (a local-path claim is once a pod uses it)", ns, name)
	}
	return c.Spec.VolumeName, nil
}

// volumeBackup writes the volume's archive to file ("-": stdout): gzipped
// unless the file ends in .tar, atomically, and only once it was read
// whole.
func volumeBackup(ctx context.Context, client *http.Client, base, pv, file string, e Env) error {
	gz := !strings.HasSuffix(file, ".tar")
	q := ""
	if gz {
		q = "?compress=gzip"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/export"+q, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return refused(resp)
	}
	var out io.Writer = e.Out
	var tmp *os.File
	if file != "-" {
		if tmp, err = os.CreateTemp(filepath.Dir(file), ".sax-k-volume-*"); err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		defer tmp.Close()
		out = tmp
	}
	counted := &counter{}
	entries, err := checkTar(io.TeeReader(resp.Body, io.MultiWriter(out, counted)), gz)
	if err != nil {
		return fmt.Errorf("back up volume %s: %w", pv, err)
	}
	if tmp != nil {
		if err := tmp.Chmod(0o600); err != nil {
			return err
		}
		if err := tmp.Sync(); err != nil {
			return err
		}
		if err := tmp.Close(); err != nil {
			return err
		}
		if err := os.Rename(tmp.Name(), file); err != nil {
			return err
		}
		fmt.Fprintf(e.Out, "backed up volume %s to %s (%d entries, %d bytes)\n", pv, file, entries, counted.n)
		return nil
	}
	fmt.Fprintf(e.ErrOut, "backed up volume %s (%d entries, %d bytes)\n", pv, entries, counted.n)
	return nil
}

// volumeRestore fills the volume from file ("-": stdin).
func volumeRestore(ctx context.Context, client *http.Client, base, pv, file string, replace bool, e Env) error {
	body := e.In
	if body == nil {
		body = os.Stdin
	}
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		body = f
	}
	q := ""
	if replace {
		q = "?replace=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/import"+q, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return refused(resp)
	}
	var rep struct{ Entries, Skipped int }
	if err := json.NewDecoder(resp.Body).Decode(&rep); err != nil {
		return fmt.Errorf("restore volume %s: the answer: %w", pv, err)
	}
	fmt.Fprintf(e.Out, "restored volume %s from %s (%d entries", pv, file, rep.Entries)
	if rep.Skipped > 0 {
		fmt.Fprintf(e.Out, "; %d devices or FIFOs left out", rep.Skipped)
	}
	fmt.Fprintln(e.Out, ")")
	return nil
}

// refused is a non-200 answer as an error: a Status's message, else the
// body.
func refused(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var st struct{ Message string }
	if json.Unmarshal(b, &st) == nil && st.Message != "" {
		return errors.New(st.Message)
	}
	return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
}

// checkTar reads a whole archive and is its number of entries: a
// transfer cut short, or a tar or gzip that doesn't end properly, is an
// error.
func checkTar(r io.Reader, gz bool) (int, error) {
	src := r
	if gz {
		zr, err := gzip.NewReader(r)
		if err != nil {
			return 0, fmt.Errorf("the archive is not gzip: %w", err)
		}
		src = zr
	}
	tr := tar.NewReader(src)
	n := 0
	for {
		_, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err == nil {
			_, err = io.Copy(io.Discard, tr)
		}
		if err != nil {
			return n, fmt.Errorf("the archive broke off after %d entries: %w", n, err)
		}
		n++
	}
	if n == 0 {
		return 0, errors.New("the archive is empty")
	}
	if _, err := io.Copy(io.Discard, src); err != nil {
		return n, fmt.Errorf("the archive's end is damaged: %w", err)
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		return n, fmt.Errorf("the transfer broke off: %w", err)
	}
	return n, nil
}

type counter struct{ n int64 }

func (c *counter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}
