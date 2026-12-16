package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/asc/sax/internal/config"
	"github.com/asc/sax/internal/modules"
	"github.com/asc/sax/internal/updater"
)

// Self-update of the core binary.

func doSelfUpdate(force bool) {
	if updater.HomebrewManaged() {
		fmt.Fprintf(os.Stderr, "sax: installed with Homebrew — run '%s' instead\n", updater.HomebrewUpgradeCommand)
		os.Exit(1)
	}
	if hint := updater.LinuxPkgHint(); hint != "" {
		fmt.Fprintf(os.Stderr, "sax: installed from a package — run '%s' instead\n", hint)
		os.Exit(1)
	}
	if version == "dev" && !force {
		fmt.Fprintln(os.Stderr, "sax: cannot update a dev build — install from a release binary (use --force to override)")
		os.Exit(1)
	}

	fmt.Printf("sax: checking for updates (current: %s)...\n", version)

	// a release build checks the update against the signed manifest, and
	// brings its installed modules along
	if version != "dev" && len(modules.TrustedKeys()) > 0 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		exe, _ := os.Executable()
		updated, err := modules.Update(ctx, pluginEnv(exe), os.Stdout)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sax: update failed: %v\n", err)
			os.Exit(1)
		}
		if !updated {
			fmt.Printf("sax: already up to date (%s)\n", version)
		}
		return
	}

	// without the release key there's no signed pkg to check: replacing
	// the binary by hand would leave the pkg's receipt behind
	if updater.PkgManaged() {
		fmt.Fprintf(os.Stderr, "sax: installed from the Mac package — %s\n", updater.PkgUpgradeHint)
		os.Exit(1)
	}

	latest, downloadURL, err := updater.CheckForUpdate(version)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sax: %v\n", err)
		os.Exit(1)
	}

	if !force && !updater.IsNewer(version, latest) {
		fmt.Printf("sax: already up to date (%s)\n", version)
		return
	}

	fmt.Printf("sax: downloading %s...\n", latest)
	if err := updater.DownloadAndReplace(downloadURL); err != nil {
		fmt.Fprintf(os.Stderr, "sax: update failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("sax: updated %s -> %s\n", version, latest)
}

func checkForUpdateBackground() {
	if version == "dev" {
		return
	}

	cfg, err := config.Load()
	if err != nil || !cfg.AutoUpdate {
		return
	}

	// If checked within the last 24 hours, use cached result
	if time.Since(cfg.LastCheckTime) < 24*time.Hour {
		if cfg.LatestVersion != "" && updater.IsNewer(version, cfg.LatestVersion) {
			fmt.Fprintf(os.Stderr, "sax: update available %s -> %s (run '%s')\n", version, cfg.LatestVersion, updateCommand())
		}
		return
	}

	latest, _, err := updater.CheckForUpdate(version)
	if err != nil {
		return
	}

	cfg.LastCheckTime = time.Now()
	cfg.LatestVersion = latest
	_ = cfg.Save()

	if updater.IsNewer(version, latest) {
		fmt.Fprintf(os.Stderr, "sax: update available %s -> %s (run '%s')\n", version, latest, updateCommand())
	}
}

// updateCommand is the upgrade command to suggest for this install.
func updateCommand() string {
	if hint := updater.ManagedHint(); hint != "" {
		return hint
	}
	return "sax update"
}
