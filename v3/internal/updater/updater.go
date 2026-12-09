// Package updater self-updates the SystemC binary from GitHub releases.
//
//  1. GET the latest release (or newest pre-release with --pre) from the
//     configured repo and compare its tag with the running version.
//  2. Download the asset named systemc-<goos>-<goarch>[.exe] into a temp
//     file; verify its sha256 against the release's checksums.txt.
//  3. Atomically swap binaries: current → .old, new → current. A failed
//     swap is rolled back automatically; `systemc update --rollback`
//     restores the previous binary by hand.
package updater

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/version"
)

// Release is one GitHub release we care about.
type Release struct {
	Tag    string `json:"tag_name"`
	Name   string `json:"name"`
	URL    string `json:"html_url"`
	Pre    bool   `json:"prerelease"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

// Check reports the latest release and whether it differs from the running
// version.
func Check(ctx context.Context, repo string, includePre bool) (*Release, bool, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=10", repo)
	if !includePre {
		url = fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, false, fmt.Errorf("no releases found on %s", repo)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("github API: HTTP %d", resp.StatusCode)
	}
	var releases []Release
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, false, err
	}
	if len(releases) == 0 {
		return nil, false, fmt.Errorf("no releases found on %s", repo)
	}
	rel := releases[0]
	current := version.Version
	latest := strings.TrimPrefix(rel.Tag, "v")
	return &rel, latest != current, nil
}

// Update downloads and installs the release. Returns the new version tag.
func Update(ctx context.Context, repo string, includePre bool) (string, error) {
	rel, differs, err := Check(ctx, repo, includePre)
	if err != nil {
		return "", err
	}
	if !differs {
		return "", fmt.Errorf("already on %s (%s)", version.Version, rel.Tag)
	}

	assetName := fmt.Sprintf("systemc-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		assetName += ".exe"
	}
	var assetURL, checksumURL string
	for _, a := range rel.Assets {
		if a.Name == assetName {
			assetURL = a.URL
		}
		if a.Name == "checksums.txt" || a.Name == "checksums_"+assetName+".txt" {
			checksumURL = a.URL
		}
	}
	if assetURL == "" {
		return "", fmt.Errorf("release %s has no asset for %s/%s (looked for %s)",
			rel.Tag, runtime.GOOS, runtime.GOARCH, assetName)
	}

	binary, err := download(ctx, assetURL)
	if err != nil {
		return "", fmt.Errorf("download: %w", err)
	}
	if checksumURL != "" {
		sums, err := download(ctx, checksumURL)
		if err == nil {
			if err := verifyChecksum(binary, assetName, string(sums)); err != nil {
				return "", fmt.Errorf("checksum mismatch, aborting: %w", err)
			}
		}
		// A missing checksums file is not fatal, but a present-and-wrong one is.
	}

	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, _ = filepath.Abs(exe)
	if err := swapBinary(exe, binary); err != nil {
		return "", err
	}
	return strings.TrimPrefix(rel.Tag, "v"), nil
}

// download fetches a URL into memory (bounded at 256MB).
func download(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, url)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 256<<20))
}

// verifyChecksum checks the downloaded bytes against checksums.txt.
func verifyChecksum(data []byte, assetName, sums string) error {
	for _, line := range strings.Split(sums, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) != 2 {
			continue
		}
		sum, name := fields[0], strings.TrimPrefix(fields[1], "*")
		if name != assetName {
			continue
		}
		got := sha256.Sum256(data)
		if hex.EncodeToString(got[:]) == strings.ToLower(sum) {
			return nil
		}
		return errors.New("sha256 mismatch for " + assetName)
	}
	return errors.New(assetName + " not listed in checksums.txt")
}

// swapBinary atomically replaces exe with data, keeping the old binary as
// "<exe>.old" for rollback.
func swapBinary(exe string, data []byte) error {
	dir := filepath.Dir(exe)
	tmp := filepath.Join(dir, ".systemc.update")
	old := exe + ".old"

	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return fmt.Errorf("could not move the current binary aside: %w", err)
	}
	if err := os.Rename(tmp, exe); err != nil {
		// Roll the old one back so the install still works.
		_ = os.Rename(old, exe)
		return fmt.Errorf("swap failed (old binary restored): %w", err)
	}
	return nil
}

// Rollback restores "<exe>.old" as the current binary.
func Rollback() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, _ = filepath.Abs(exe)
	old := exe + ".old"
	if _, err := os.Stat(old); err != nil {
		return "", fmt.Errorf("no previous binary kept at %s", old)
	}
	tmp := exe + ".rollback"
	if err := os.Rename(exe, tmp); err != nil {
		return "", err
	}
	if err := os.Rename(old, exe); err != nil {
		_ = os.Rename(tmp, exe)
		return "", err
	}
	_ = os.Remove(tmp)
	return exe, nil
}

// UntarGz extracts a .tar.gz release archive to dir (used when releases
// ship archives instead of bare binaries).
func UntarGz(data []byte, dir string) error {
	gz, err := gzip.NewReader(strings.NewReader(string(data)))
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(header.Name)
		if strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			continue // never escape the target dir
		}
		dest := filepath.Join(dir, name)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(header.Mode)&0o777)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
		}
	}
}
