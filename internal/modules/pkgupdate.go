package modules

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// FetchPackages downloads and verifies version's packages.json: the Mac
// pkgs, signed with the release key as modules.json is.
func (in Installer) FetchPackages(ctx context.Context, version string) (Manifest, error) {
	return in.fetchSigned(ctx, version, PackagesName, PackagesSignatureName)
}

// updatePkg downloads version's Mac pkg for this platform, checks its size
// and sha256 against the signed packages.json, and installs it with
// InstallPkg.
func (in Installer) updatePkg(ctx context.Context, version string) error {
	m, err := in.FetchPackages(ctx, version)
	if err != nil {
		return fmt.Errorf("sax %s's Mac package: %w", version, err)
	}
	a, ok := m.Lookup(PkgName, in.Platform)
	if !ok {
		return fmt.Errorf("sax %s has no Mac package for %s", version, in.Platform)
	}
	dir, err := os.MkdirTemp("", "sax-pkg-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	fmt.Fprintf(in.progress(), "downloading the sax %s package (%s)...\n", version, humanSize(a.Size))
	tmp, err := in.download(ctx, a, dir)
	if err != nil {
		return fmt.Errorf("sax %s package: %w", version, err)
	}
	// the installer and pkgutil go by the extension
	pkg := filepath.Join(dir, "sax-"+version+".pkg")
	if err := os.Rename(tmp, pkg); err != nil {
		return err
	}
	fmt.Fprintf(in.progress(), "installing it (sudo may ask for your password)...\n")
	return in.InstallPkg(ctx, pkg, a.SHA256)
}
