package sandbox

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/client"
)

// HomeFile is a file put in the sandbox user's home before it starts,
// owned by that user.
type HomeFile struct {
	Name string // relative to the home directory, e.g. .claude.json
	Data []byte
	Mode int64
}

// FileCopier is the engine's docker cp; *client.Client implements it.
type FileCopier interface {
	CopyFromContainer(ctx context.Context, id string, o client.CopyFromContainerOptions) (client.CopyFromContainerResult, error)
	CopyToContainer(ctx context.Context, id string, o client.CopyToContainerOptions) (client.CopyToContainerResult, error)
}

var _ FileCopier = (*client.Client)(nil)

// account is a user's home and ids, from the image's /etc/passwd.
type account struct {
	home     string
	uid, gid int
}

// seedHome writes files into the home of the container's user (user, or
// the image's when empty) before the container starts.
func seedHome(ctx context.Context, e Engine, id, image, user string, files []HomeFile) error {
	fc, ok := e.(FileCopier)
	if !ok {
		return errors.New("this engine can't copy files into a container")
	}
	if user == "" {
		res, err := e.ImageInspect(ctx, image)
		if err != nil {
			return fmt.Errorf("read %s's user: %w", image, err)
		}
		if res.Config != nil {
			user = res.Config.User
		}
	}
	passwd, err := readFile(ctx, fc, id, "/etc/passwd")
	if err != nil {
		return err
	}
	acct, err := lookupAccount(passwd, user)
	if err != nil {
		return err
	}
	data, err := homeTar(files, acct)
	if err != nil {
		return err
	}
	if _, err := fc.CopyToContainer(ctx, id, client.CopyToContainerOptions{DestinationPath: acct.home, Content: bytes.NewReader(data)}); err != nil {
		return fmt.Errorf("copy into %s: %w", acct.home, err)
	}
	return nil
}

// readFile is one file of the container, out of docker cp's tar.
func readFile(ctx context.Context, fc FileCopier, id, p string) ([]byte, error) {
	res, err := fc.CopyFromContainer(ctx, id, client.CopyFromContainerOptions{SourcePath: p})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p, err)
	}
	defer res.Content.Close()
	tr := tar.NewReader(res.Content)
	for {
		h, err := tr.Next()
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		if h.Typeflag == tar.TypeReg {
			return io.ReadAll(io.LimitReader(tr, 1<<20))
		}
	}
}

// lookupAccount finds user (name or uid, an optional :group ignored;
// empty is root) in passwd.
func lookupAccount(passwd []byte, user string) (account, error) {
	name, _, _ := strings.Cut(user, ":")
	if name == "" {
		name = "0"
	}
	sc := bufio.NewScanner(bytes.NewReader(passwd))
	for sc.Scan() {
		f := strings.Split(sc.Text(), ":")
		if len(f) < 7 || (f[0] != name && f[2] != name) {
			continue
		}
		uid, err1 := strconv.Atoi(f[2])
		gid, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil || !path.IsAbs(f[5]) {
			return account{}, fmt.Errorf("user %s's /etc/passwd entry is malformed", name)
		}
		return account{home: path.Clean(f[5]), uid: uid, gid: gid}, nil
	}
	return account{}, fmt.Errorf("user %s isn't in the image's /etc/passwd, so it has no home", name)
}

// homeTar is files as a tar owned by acct.
func homeTar(files []HomeFile, acct account) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range files {
		name := path.Clean(f.Name)
		if name == "." || path.IsAbs(name) || strings.HasPrefix(name, "../") || name == ".." || strings.Contains(name, "/") {
			return nil, fmt.Errorf("home file %q: give a name in the home directory", f.Name)
		}
		mode := f.Mode
		if mode == 0 {
			mode = 0o600
		}
		h := &tar.Header{Name: name, Mode: mode, Size: int64(len(f.Data)), Uid: acct.uid, Gid: acct.gid,
			Typeflag: tar.TypeReg, ModTime: time.Now()}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), tw.Close()
}
