//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
	"golang.org/x/term"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/cmrun"
	"github.com/asc/sax/internal/regauth"
)

func cmLogs(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	fs := cmFlags("logs", &m)
	follow := fs.Bool("f", false, "")
	fs.BoolVar(follow, "follow", false, "")
	tail := fs.String("n", "all", "")
	fs.StringVar(tail, "tail", "all", "")
	ts := fs.Bool("t", false, "")
	fs.BoolVar(ts, "timestamps", false, "")
	since := fs.String("since", "", "")
	pos, err := needArgs(fs, args, 1, "a container")
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return usageError{errors.New("logs takes one container")}
	}
	insp, err := e.ContainerInspect(ctx, pos[0], client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	rc, err := e.ContainerLogs(ctx, pos[0], client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true,
		Follow: *follow, Tail: *tail, Timestamps: *ts, Since: *since})
	if err != nil {
		return err
	}
	defer rc.Close()
	stopRead := context.AfterFunc(ctx, func() { _ = rc.Close() }) // Ctrl-C ends -f
	defer stopRead()
	if insp.Container.Config != nil && insp.Container.Config.Tty {
		_, err = io.Copy(dio.out, rc)
	} else {
		_, err = stdcopy.StdCopy(dio.out, dio.errOut, rc)
	}
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("read logs: %w", err)
	}
	return nil
}

// parseCMExec reads docker exec's flags: CONTAINER COMMAND [ARG...].
func parseCMExec(args []string) (string, cmm.ExecOptions, error) {
	var m string
	var o cmm.ExecOptions
	var env multiFlag
	fs := cmFlags("exec", &m)
	fs.BoolVar(&o.Detach, "d", false, "")
	fs.BoolVar(&o.Detach, "detach", false, "")
	fs.BoolVar(&o.Interactive, "i", false, "")
	fs.BoolVar(&o.Interactive, "interactive", false, "")
	fs.BoolVar(&o.TTY, "t", false, "")
	fs.BoolVar(&o.TTY, "tty", false, "")
	fs.BoolVar(&o.Privileged, "privileged", false, "")
	for _, n := range []string{"u", "user"} {
		fs.StringVar(&o.User, n, "", "")
	}
	for _, n := range []string{"w", "workdir"} {
		fs.StringVar(&o.WorkingDir, n, "", "")
	}
	fs.Var(&env, "e", "")
	fs.Var(&env, "env", "")
	if err := fs.Parse(expandShortFlags(args)); err != nil {
		return "", o, usageError{err}
	}
	if fs.NArg() < 2 {
		return "", o, usageError{errors.New("exec needs a container and a command")}
	}
	o.Cmd, o.Env = fs.Args()[1:], resolveEnv(env, os.LookupEnv)
	return fs.Arg(0), o, nil
}

func cmExec(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	id, o, err := parseCMExec(args)
	if err != nil {
		return err
	}
	if o.Interactive && o.TTY && !dio.stdinTTY {
		return errors.New("the input device is not a TTY: drop -t, or run it in a terminal")
	}
	if o.TTY {
		if w, h, ok := dio.size(); ok {
			o.Width, o.Height = w, h
		}
		if o.Interactive {
			restore, err := dio.makeRaw()
			if err != nil {
				return err
			}
			defer restore()
		}
	}
	var stdin io.Reader
	if o.Interactive {
		stdin = dio.stdin
	}
	code, err := cmm.ExecIn(ctx, e, id, o, stdin, dio.out, dio.errOut)
	if err != nil {
		return err
	}
	if code != 0 {
		return cmExitError{code}
	}
	return nil
}

func cmImages(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	fs := cmFlags("images", &m)
	all := fs.Bool("a", false, "")
	fs.BoolVar(all, "all", false, "")
	quiet := fs.Bool("q", false, "")
	fs.BoolVar(quiet, "quiet", false, "")
	if _, err := needArgs(fs, args, 0, ""); err != nil {
		return err
	}
	res, err := e.ImageList(ctx, client.ImageListOptions{All: *all})
	if err != nil {
		return err
	}
	if *quiet {
		for _, im := range res.Items {
			fmt.Fprintln(dio.out, shortID(im.ID))
		}
		return nil
	}
	tw := tabwriter.NewWriter(dio.out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "REPOSITORY\tTAG\tIMAGE ID\tCREATED\tSIZE")
	for _, im := range res.Items {
		tags := im.RepoTags
		if len(tags) == 0 {
			tags = []string{"<none>:<none>"}
		}
		for _, t := range tags {
			repo, tag := splitTag(t)
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", repo, tag, shortID(im.ID), ago(dio.now(), im.Created), humanSize(im.Size))
		}
	}
	return tw.Flush()
}

// splitTag cuts repo:tag at the last colon after the last slash.
func splitTag(ref string) (repo, tag string) {
	i := strings.LastIndex(ref, ":")
	if i < 0 || i < strings.LastIndex(ref, "/") {
		return ref, "<none>"
	}
	return ref[:i], ref[i+1:]
}

// humanSize is docker's decimal size, 3 significant digits: 9.22MB.
func humanSize(n int64) string {
	units := []string{"B", "kB", "MB", "GB", "TB"}
	f, i := float64(n), 0
	for f >= 1000 && i < len(units)-1 {
		f /= 1000
		i++
	}
	return fmt.Sprintf("%.3g%s", f, units[i])
}

func cmPull(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	refs, err := needArgs(cmFlags("pull", &m), args, 1, "an image")
	if err != nil {
		return err
	}
	auth := regauth.PullAuthFunc()
	for _, ref := range refs {
		fmt.Fprintf(dio.errOut, "Pulling %s...\n", ref)
		if _, err := cmrun.EnsureImage(ctx, e, ref, "always", auth); err != nil {
			return err
		}
		fmt.Fprintln(dio.out, ref)
	}
	return nil
}

func cmRmi(ctx context.Context, e cmDockerEngine, args []string, dio dockerIO) error {
	var m string
	fs := cmFlags("rmi", &m)
	force := fs.Bool("f", false, "")
	fs.BoolVar(force, "force", false, "")
	refs, err := needArgs(fs, args, 1, "an image")
	if err != nil {
		return err
	}
	failed := 0
	for _, ref := range refs {
		res, err := e.ImageRemove(ctx, ref, client.ImageRemoveOptions{Force: *force})
		if err != nil {
			fmt.Fprintf(dio.errOut, "%s: %v\n", ref, err)
			failed++
			continue
		}
		for _, d := range res.Items {
			if d.Untagged != "" {
				fmt.Fprintln(dio.out, "Untagged:", d.Untagged)
			}
			if d.Deleted != "" {
				fmt.Fprintln(dio.out, "Deleted:", d.Deleted)
			}
		}
	}
	if failed > 0 {
		return cmExitError{1}
	}
	return nil
}

// terminalDockerIO is dockerIO on the process's terminal.
func terminalDockerIO() dockerIO {
	in, out := int(os.Stdin.Fd()), int(os.Stdout.Fd())
	return dockerIO{stdin: os.Stdin, out: os.Stdout, errOut: os.Stderr, stdinTTY: term.IsTerminal(in), now: time.Now,
		size: func() (uint, uint, bool) {
			w, h, err := term.GetSize(out)
			return uint(max(w, 0)), uint(max(h, 0)), err == nil
		},
		makeRaw: func() (func(), error) {
			old, err := term.MakeRaw(in)
			if err != nil {
				return nil, fmt.Errorf("raw terminal: %w", err)
			}
			return func() { _ = term.Restore(in, old) }, nil
		}}
}
