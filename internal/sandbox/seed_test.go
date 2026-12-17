package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/moby/moby/client"
)

const testPasswd = "root:x:0:0:root:/root:/bin/bash\n" +
	"broken\n" +
	"agent:x:1000:1001::/home/agent:/bin/bash\n" +
	"bad:x:u:g::/home/bad:/bin/sh\n" +
	"rel:x:7:7::home/rel:/bin/sh\n"

// copyEngine is fakeEngine with docker cp.
type copyEngine struct {
	*fakeEngine
	passwd  string
	readErr error
	copyErr error
	dest    string
	got     map[string]*tar.Header
	data    map[string]string
}

func (c *copyEngine) CopyFromContainer(_ context.Context, _ string, o client.CopyFromContainerOptions) (client.CopyFromContainerResult, error) {
	if c.readErr != nil {
		return client.CopyFromContainerResult{}, c.readErr
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "passwd", Mode: 0o644, Size: int64(len(c.passwd)), Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte(c.passwd))
	_ = tw.Close()
	if o.SourcePath != "/etc/passwd" {
		return client.CopyFromContainerResult{}, errors.New("unexpected path " + o.SourcePath)
	}
	return client.CopyFromContainerResult{Content: io.NopCloser(&buf)}, nil
}

func (c *copyEngine) CopyToContainer(_ context.Context, _ string, o client.CopyToContainerOptions) (client.CopyToContainerResult, error) {
	if c.copyErr != nil {
		return client.CopyToContainerResult{}, c.copyErr
	}
	c.dest, c.got, c.data = o.DestinationPath, map[string]*tar.Header{}, map[string]string{}
	tr := tar.NewReader(o.Content)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		b, _ := io.ReadAll(tr)
		c.got[h.Name], c.data[h.Name] = h, string(b)
	}
	return client.CopyToContainerResult{}, nil
}

func seedOptions(user string) Options {
	o := baseOptions()
	o.TTY, o.User = false, user
	o.HomeFiles = []HomeFile{{Name: ".claude.json", Data: []byte(`{"x":1}`)}}
	return o
}

func TestRunSeedsHomeFiles(t *testing.T) {
	for _, tt := range []struct {
		user, home string
		uid, gid   int
	}{
		{"agent", "/home/agent", 1000, 1001},
		{"1000:5", "/home/agent", 1000, 1001},
		{"", "/root", 0, 0},
	} {
		c := &copyEngine{fakeEngine: newFake(), passwd: testPasswd}
		var errOut bytes.Buffer
		if _, err := Run(context.Background(), c, seedOptions(tt.user), strings.NewReader(""), io.Discard, &errOut); err != nil {
			t.Fatal(err)
		}
		h := c.got[".claude.json"]
		if c.dest != tt.home || h == nil || h.Uid != tt.uid || h.Gid != tt.gid || h.Mode != 0o600 || c.data[".claude.json"] != `{"x":1}` {
			t.Fatalf("user %q: dest %q header %+v", tt.user, c.dest, h)
		}
		if strings.Contains(errOut.String(), "not written") {
			t.Fatalf("user %q: %s", tt.user, errOut.String())
		}
	}
}

func TestRunSeedFailuresOnlyWarn(t *testing.T) {
	tests := []struct {
		name string
		c    *copyEngine
		user string
		want string
	}{
		{"unknown user", &copyEngine{passwd: testPasswd}, "nobody", "isn't in the image's /etc/passwd"},
		{"malformed ids", &copyEngine{passwd: testPasswd}, "bad", "malformed"},
		{"relative home", &copyEngine{passwd: testPasswd}, "rel", "malformed"},
		{"read fails", &copyEngine{readErr: errors.New("boom")}, "agent", "read /etc/passwd: boom"},
		{"copy fails", &copyEngine{passwd: testPasswd, copyErr: errors.New("ro")}, "agent", "copy into /home/agent: ro"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.c.fakeEngine = newFake()
			var errOut bytes.Buffer
			code, err := Run(context.Background(), tt.c, seedOptions(tt.user), strings.NewReader(""), io.Discard, &errOut)
			if err != nil || code != 0 {
				t.Fatalf("run = %d %v", code, err)
			}
			if !strings.Contains(errOut.String(), "home files not written") || !strings.Contains(errOut.String(), tt.want) {
				t.Fatalf("stderr = %q, want %q", errOut.String(), tt.want)
			}
		})
	}
}

func TestRunSeedNeedsCopier(t *testing.T) {
	f := newFake()
	var errOut bytes.Buffer
	if _, err := Run(context.Background(), f, seedOptions("agent"), strings.NewReader(""), io.Discard, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "can't copy files") {
		t.Fatalf("stderr = %q", errOut.String())
	}
}

func TestHomeTarRefusesPaths(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../x", "/etc/x", "a/b"} {
		if _, err := homeTar([]HomeFile{{Name: name}}, account{home: "/root"}); err == nil {
			t.Errorf("%q accepted", name)
		}
	}
}
