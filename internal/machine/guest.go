package machine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// GuestPin is a guest image release (guest-v*) and the sha256 of each of
// its files sax downloads.
type GuestPin struct {
	Tag    string
	SHA256 map[string]string // file name -> hex sha256
}

// guestBaseURL is where releases are downloaded from: SAX_GUEST_URL
// (tests, mirrors) overrides it.
const guestBaseURL = "https://github.com/ASCtheone/sax/releases/download"

// stampSuffix marks a file sax downloaded and verified: it holds the
// sha256 it was checked against. Files without one (machine/install-dev.sh)
// are never replaced.
const stampSuffix = ".sax-sha256"

// stampReplacing is the stamp while a file is swapped: it matches no pin,
// so a swap cut short is downloaded again.
const stampReplacing = "replacing"

// guestTimeout bounds one file's download (the root filesystem is about
// 140 MB).
const guestTimeout = 30 * time.Minute

// EnsureGuest downloads the guest kernel and root filesystem this sax is
// pinned to into the assets dir, when they are missing or an earlier
// download of another pin. Only Apple silicon's machine boots them (the
// guest is arm64).
func EnsureGuest(ctx context.Context, getenv func(string) string, progress io.Writer) error {
	if goos != "darwin" || goarch != "arm64" {
		return nil
	}
	return ensureGuest(ctx, getenv, guestPin, progress)
}

func ensureGuest(ctx context.Context, getenv func(string) string, pin GuestPin, progress io.Writer) error {
	if pin.Tag == "" {
		return nil
	}
	dir := AssetsDir(getenv)
	base := guestBaseURL
	if u := getenv("SAX_GUEST_URL"); u != "" {
		base = strings.TrimSuffix(u, "/")
	}
	names := make([]string, 0, len(pin.SHA256))
	for n := range pin.SHA256 {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, name := range names {
		want := pin.SHA256[name]
		dest := filepath.Join(dir, name)
		if !needsDownload(dest, want) {
			continue
		}
		fmt.Fprintf(progress, "downloading %s from %s...\n", name, pin.Tag)
		if err := download(ctx, base+"/"+pin.Tag+"/"+name, dest, want); err != nil {
			return fmt.Errorf("guest image %s: %w", name, err)
		}
	}
	return nil
}

// needsDownload: dest is missing, or sax downloaded it for another pin.
func needsDownload(dest, want string) bool {
	if !isFile(dest) {
		return true
	}
	stamp, err := os.ReadFile(dest + stampSuffix)
	if err != nil {
		return false // not sax's: a dev build
	}
	return strings.TrimSpace(string(stamp)) != want
}

// download fetches url to dest, checking its sha256 before it replaces
// anything.
func download(ctx context.Context, url, dest, want string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, guestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", url, resp.Status)
	}
	// partial files of a download cut short (Ctrl-C skips the cleanup)
	if old, _ := filepath.Glob(filepath.Join(filepath.Dir(dest), filepath.Base(dest)+".part*")); len(old) > 0 {
		for _, p := range old {
			_ = os.Remove(p)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+".part*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // after the rename: nothing
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), resp.Body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return errors.New("sha256 mismatch: got " + got + ", want " + want)
	}
	// the stamp says "replacing" while the file is swapped, so a swap cut
	// short is neither a match nor taken for a dev install
	if err := os.WriteFile(dest+stampSuffix, []byte(stampReplacing+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), dest); err != nil {
		return err
	}
	return os.WriteFile(dest+stampSuffix, []byte(want+"\n"), 0o644)
}
