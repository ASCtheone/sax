package updater

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	repoOwner = "ASCtheone"
	repoName  = "sax"
	apiURL    = "https://api.github.com/repos/" + repoOwner + "/" + repoName + "/releases/latest"
)

type Release struct {
	TagName string  `json:"tag_name"`
	Assets  []Asset `json:"assets"`
}

type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// CheckForUpdate queries the GitHub API for the latest release.
// Returns the release tag and download URL for the current platform, or an error.
func CheckForUpdate(currentVersion string) (latestVersion string, downloadURL string, err error) {
	req, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("GitHub API request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return "", "", fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}

	var rel Release
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return "", "", fmt.Errorf("failed to decode release: %w", err)
	}

	binaryName := fmt.Sprintf("sax-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}

	for _, a := range rel.Assets {
		if a.Name == binaryName {
			return rel.TagName, a.BrowserDownloadURL, nil
		}
	}

	return rel.TagName, "", fmt.Errorf("no binary found for %s/%s in release %s", runtime.GOOS, runtime.GOARCH, rel.TagName)
}

// IsNewer returns true if latest represents a newer version than current.
// Tags look like "v1.7.0", "v1.7.0-rc1" or "v0.1.0-20250101-120000-abc1234":
// the numeric core is compared numerically, then a release beats its
// pre-releases, and pre-release suffixes compare as text (dated ones sort).
// If either tag is not of that form, any different tag counts as newer.
func IsNewer(current, latest string) bool {
	current = strings.TrimPrefix(current, "v")
	latest = strings.TrimPrefix(latest, "v")
	if latest == "" || latest == current {
		return false
	}
	cur, curPre, ok1 := parseVersion(current)
	lat, latPre, ok2 := parseVersion(latest)
	if !ok1 || !ok2 {
		return true
	}
	for i := range cur {
		if cur[i] != lat[i] {
			return lat[i] > cur[i]
		}
	}
	switch {
	case curPre == latPre:
		return false
	case latPre == "":
		return true
	case curPre == "":
		return false
	}
	return latPre > curPre
}

// parseVersion splits "1.7.0-rc1" into [1 7 0] and "rc1". Missing minor or
// patch numbers count as 0.
func parseVersion(v string) (nums [3]int, pre string, ok bool) {
	core, pre, _ := strings.Cut(v, "-")
	parts := strings.Split(core, ".")
	if len(parts) > len(nums) {
		return nums, "", false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nums, "", false
		}
		nums[i] = n
	}
	return nums, pre, true
}

// DownloadAndReplace downloads the binary from url and replaces the running executable.
func DownloadAndReplace(url string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("get executable path: %w", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("resolve symlinks: %w", err)
	}

	resp, err := http.Get(url)
	if err != nil {
		return fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return fmt.Errorf("download returned %d", resp.StatusCode)
	}

	// Write to temp file in same directory as exe (so rename works on same filesystem)
	tmpFile := exe + ".tmp"
	f, err := os.OpenFile(tmpFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}

	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		os.Remove(tmpFile)
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmpFile)
		return fmt.Errorf("close temp file: %w", err)
	}

	return replaceBinary(exe, tmpFile)
}

// ReplaceExecutable replaces the executable exe with the file tmpFile (in
// exe's directory, so the rename stays on one filesystem). tmpFile is
// gone afterwards, whether or not it worked.
func ReplaceExecutable(exe, tmpFile string) error {
	return replaceBinary(exe, tmpFile)
}
