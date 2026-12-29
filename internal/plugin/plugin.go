package plugin

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const DefaultRepo = "adu013/karnadhar-providers"

// BinaryName returns the executable filename for a cloud provider (e.g., "karnadhar-provider-aws")
func BinaryName(provider string) string {
	name := "karnadhar-provider-" + strings.ToLower(strings.TrimSpace(provider))
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// UserPluginDir returns ~/.karnadhar/plugins.
func UserPluginDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".karnadhar", "plugins"), nil
}

// Resolves locates the provider binary in:
// 1. ./.karnadhar/plugins/<binary>
// 2. ~/.karnadhar/plugins/<binary>
// 3. System $PATH
func Resolve(workDir, provider string) (string, error) {
	bin := BinaryName(provider)

	localPath := filepath.Join(workDir, ".karnadhar", "plugins", bin)
	if isExecutable(localPath) {
		return localPath, nil
	}

	if userDir, err := UserPluginDir(); err == nil {
		userPath := filepath.Join(userDir, bin)
		if isExecutable(userPath) {
			return userPath, nil
		}
	}

	if pathBin, err := exec.LookPath(bin); err == nil {
		return pathBin, nil
	}

	return "", fmt.Errorf(
		"provider plugin %q is not installed; run karnadhar plugin install %s",
		bin, strings.ToLower(strings.TrimSpace(provider)),
	)
}

// Install downloads the pre-built provider binary from Github Releases into ~/.karnadhar/plugins/
// (falling back to `go install https://github.com/<provider>@latest` if no release binary exists yet.)
func Install(provider, version string) (string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return "", fmt.Errorf("provider name is required (e.g., aws, gcp, digitalocean)")
	}

	destDir, err := UserPluginDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", fmt.Errorf("create plugin directory %s: %w", destDir, err)
	}

	bin := BinaryName(provider)
	destPath := filepath.Join(destDir, bin)

	// Try pre-built GitHub Release binary first
	url := releaseDownloadUrl(provider, version)
	if err := downloadBinary(url, destPath); err == nil {
		return destPath, nil
	}

	// Fallback to `go install github.com/<provider>@latest`
	if _, goErr := exec.LookPath("go"); goErr == nil {
		// e.g., github.com/adu013/karnadhar-providers@latest
		modTarget := fmt.Sprintf("github.com/%s/%s@latest", DefaultRepo, provider)
		if version != "" && version != "latest" {
			// e.g., github.com/adu013/karnadhar-providers@aws/v1.0.0
			modTarget = fmt.Sprintf("github.com/%s/%s@%s/%s", DefaultRepo, provider, provider, version)
		}
		cmd := exec.Command("go", "install", modTarget)
		cmd.Env = append(os.Environ(), "GOBIN="+destDir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf(
				"failed to install %s via release or go install (%s): %w",
				bin, strings.TrimSpace(string(out)), err,
			)
		}
		rawName := provider
		if runtime.GOOS == "windows" {
			rawName += ".exe"
		}
		rawPath := filepath.Join(destDir, rawName)
		if isExecutable(rawPath) {
			_ = os.Rename(rawPath, destPath)
		}
		if isExecutable(destPath) {
			return destPath, nil
		}
	}

	return "", fmt.Errorf(
		"could not install %s (checked %s and `go install`); verify provider %q exists in https://github.com/%s",
		bin, url, provider, DefaultRepo,
	)
}

// ListInstalled returns all installed karnadhar-provider-*binaries in~/.karnadhar/plugins.
func ListInstalled() ([]string, error) {
	dir, err := UserPluginDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var installed []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "karnadhar-provider-") {
			installed = append(installed, e.Name())
		}
	}
	return installed, nil
}

func releaseDownloadUrl(provider, version string) string {
	asset := fmt.Sprintf("karnadhar-provider-%s-%s-%s", provider, runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		asset += ".exe"
	}
	if version == "" || version == "latest" {
		return fmt.Sprintf("https://github.com/%s/releases/latest/download/%s", DefaultRepo, asset)
	}
	return fmt.Sprintf("https://github.com/%s/releases/download/%s/%s/%s", DefaultRepo, provider, version, asset)
}

func downloadBinary(url, destPath string) error {
	resp, err := http.Get(url) // nolint:gosec
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}

	tempPath := destPath + ".tmp"
	f, err := os.OpenFile(tempPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		_ = os.Remove(tempPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	return os.Rename(tempPath, destPath)
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}
