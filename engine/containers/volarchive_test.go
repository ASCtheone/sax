package containers

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

// probeWriter records, at the first write, whether each watched task was
// frozen; it fails every write with err.
type probeWriter struct {
	rt      *fakeRuntime
	ids     []string
	err     error
	frozen  map[string]bool
	written bytes.Buffer
}

func (p *probeWriter) Write(b []byte) (int, error) {
	if p.frozen == nil {
		p.frozen = map[string]bool{}
		for _, id := range p.ids {
			p.frozen[id] = p.rt.task(id).isPaused()
		}
	}
	if p.err != nil {
		return 0, p.err
	}
	return p.written.Write(b)
}

// volumeSetup: web (running) and old (stopped) mount data; other
// (running) mounts another volume.
func volumeSetup(t *testing.T) (m *Manager, rt *fakeRuntime, web, old, other string) {
	t.Helper()
	rt = newFakeRuntime()
	m, _ = newTestManager(t, rt)
	ctx := context.Background()
	web = create(t, m, "web", container.Config{}, container.HostConfig{Binds: []string{"data:/d"}})
	old = create(t, m, "old", container.Config{}, container.HostConfig{Binds: []string{"data:/d"}})
	other = create(t, m, "other", container.Config{}, container.HostConfig{Binds: []string{"misc:/d"}})
	for _, id := range []string{web, other} {
		if err := m.StartContainer(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(m.vols.Path("data"), "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return m, rt, web, old, other
}

func TestVolumeExportPause(t *testing.T) {
	writeFail := errors.New("client went away")
	for _, tc := range []struct {
		name       string
		pause      bool
		writeErr   error
		wantFrozen bool
	}{
		{"paused", true, nil, true},
		{"not paused", false, nil, false},
		{"client gone", true, writeFail, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, rt, web, _, other := volumeSetup(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.writeErr != nil {
				cancel() // the request's context ends with the client
			}
			w := &probeWriter{rt: rt, ids: []string{web, other}, err: tc.writeErr}
			err := m.VolumeExport(ctx, "data", api.VolumeExportOptions{Pause: tc.pause}, w)
			if !errors.Is(err, tc.writeErr) || (tc.writeErr == nil) != (err == nil) {
				t.Fatalf("export = %v, want %v", err, tc.writeErr)
			}
			if w.frozen[web] != tc.wantFrozen || w.frozen[other] {
				t.Fatalf("during export frozen = %v, want web %v and other not", w.frozen, tc.wantFrozen)
			}
			if rt.task(web).isPaused() || m.isPaused(web) {
				t.Fatal("web left paused")
			}
			if m.vols.Busy("data") != "" {
				t.Fatal("volume still claimed")
			}
			if tc.writeErr == nil {
				assertTarHas(t, w.written.Bytes(), "f")
			}
		})
	}
}

func TestVolumeExportLeavesPausedPaused(t *testing.T) {
	m, rt, web, _, _ := volumeSetup(t)
	ctx := context.Background()
	if err := m.PauseContainer(ctx, web); err != nil {
		t.Fatal(err)
	}
	if err := m.VolumeExport(ctx, "data", api.VolumeExportOptions{Pause: true}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !rt.task(web).isPaused() || !m.isPaused(web) {
		t.Fatal("export unpaused a container the user had paused")
	}
}

func TestVolumeExportPauseFailure(t *testing.T) {
	m, rt, web, old, _ := volumeSetup(t)
	ctx := context.Background()
	if err := m.StartContainer(ctx, old); err != nil {
		t.Fatal(err)
	}
	// whichever is paused second fails: the first must be thawed again
	rt.task(web).pauseErr = errors.New("freezer broke")
	rt.task(old).pauseErr = errors.New("freezer broke")
	var buf bytes.Buffer
	err := m.VolumeExport(ctx, "data", api.VolumeExportOptions{Pause: true}, &buf)
	if err == nil || !strings.Contains(err.Error(), "freezer broke") {
		t.Fatalf("export = %v", err)
	}
	if buf.Len() != 0 {
		t.Fatal("data written though the pause failed")
	}
	for _, id := range []string{web, old} {
		if rt.task(id).isPaused() || m.isPaused(id) {
			t.Fatalf("%s left paused", id[:12])
		}
	}
	rt.task(web).pauseErr = nil
	if err := m.VolumeExport(ctx, "data", api.VolumeExportOptions{Pause: true}, &buf); err == nil {
		t.Fatal("old still fails to pause, export must fail")
	}
	if rt.task(web).isPaused() {
		t.Fatal("web left paused after old failed")
	}
}

func TestVolumeExportMissing(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime())
	if err := m.VolumeExport(context.Background(), "nope", api.VolumeExportOptions{}, io.Discard); errs.Status(err) != 404 {
		t.Fatalf("export missing = %v", err)
	}
}

func TestVolumeImportRefusedWhileUp(t *testing.T) {
	m, _, web, old, _ := volumeSetup(t)
	ctx := context.Background()
	archive := tarWith(t, "restored")
	_, err := m.VolumeImport(ctx, "data", api.VolumeImportOptions{Replace: true}, bytes.NewReader(archive))
	if errs.Status(err) != 409 || !strings.Contains(err.Error(), "web") {
		t.Fatalf("import while web runs = %v", err)
	}
	if m.vols.Busy("data") != "" {
		t.Fatal("refused import kept the claim")
	}
	if err := m.StopContainer(ctx, web, api.StopOptions{Timeout: ptr(0)}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, web, container.WaitConditionNotRunning)
	if _, err := m.VolumeImport(ctx, "data", api.VolumeImportOptions{}, bytes.NewReader(archive)); errs.Status(err) != 409 {
		t.Fatalf("import into data without replace = %v", err)
	}
	rep, err := m.VolumeImport(ctx, "data", api.VolumeImportOptions{Replace: true}, bytes.NewReader(archive))
	if err != nil || rep.Entries != 1 {
		t.Fatalf("import = %+v, %v", rep, err)
	}
	if b, _ := os.ReadFile(filepath.Join(m.vols.Path("data"), "restored")); string(b) != "restored" {
		t.Fatalf("restored = %q", b)
	}
	if _, err := m.VolumeImport(ctx, "nope", api.VolumeImportOptions{}, bytes.NewReader(archive)); errs.Status(err) != 404 {
		t.Fatalf("import missing = %v", err)
	}
	// a container doesn't start on a volume being restored
	release, err := m.vols.Claim("data", "restored")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.StartContainer(ctx, old); errs.Status(err) != 409 || !strings.Contains(err.Error(), "being restored") {
		t.Fatalf("start during restore = %v", err)
	}
	release()
	if err := m.StartContainer(ctx, old); err != nil {
		t.Fatal(err)
	}
}

func tarWith(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	hdr := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(name)), Uid: os.Getuid(), Gid: os.Getgid()}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(name)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func assertTarHas(t *testing.T, b []byte, name string) {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err != nil {
			t.Fatalf("%s not in the export: %v", name, err)
		}
		if h.Name == name {
			return
		}
	}
}
