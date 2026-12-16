//go:build linux

package vmm

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/kernel/hypeman/lib/paths"
)

// The Cloud Hypervisor binaries are large release artifacts and are not
// committed to the repository. The embed pattern matches the placeholder
// file shipped in the repo; consumers that actually start Cloud Hypervisor
// must first populate the binaries via `make download-ch-binaries`.
// Library consumers that never start Cloud Hypervisor (e.g. firepaas, which
// only uses Firecracker) can build without downloading them.
//
//go:embed binaries/cloud-hypervisor
var binaryFS embed.FS

type CHVersion string

const (
	V49_0 CHVersion = "v49.0"
	V51_1 CHVersion = "v51.1"
	V51_2 CHVersion = "v51.2"
)

const DefaultVersion = V51_2

var SupportedVersions = []CHVersion{V49_0, V51_1, V51_2}

// ExtractBinary extracts the embedded Cloud Hypervisor binary to the data directory
func ExtractBinary(p *paths.Paths, version CHVersion) (string, error) {
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x86_64"
	} else if arch == "arm64" {
		arch = "aarch64"
	}

	embeddedPath := fmt.Sprintf("binaries/cloud-hypervisor/%s/%s/cloud-hypervisor", version, arch)
	extractPath := p.SystemBinary(string(version), arch)

	// Check if already extracted
	if _, err := os.Stat(extractPath); err == nil {
		return extractPath, nil
	}

	extractDir := filepath.Dir(extractPath)
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		return "", fmt.Errorf("create binaries dir: %w", err)
	}

	lockFile, err := os.OpenFile(extractPath+".lock", os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return "", fmt.Errorf("open extraction lock: %w", err)
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		return "", fmt.Errorf("lock extraction: %w", err)
	}
	defer syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)

	// Another process may have extracted it while we waited on the lock.
	if _, err := os.Stat(extractPath); err == nil {
		return extractPath, nil
	}

	// Read embedded binary
	data, err := binaryFS.ReadFile(embeddedPath)
	if err != nil {
		return "", fmt.Errorf("read embedded binary: %w", err)
	}

	// A placeholder payload means the release artifact was never downloaded
	// into this checkout/module. Point the operator at the fix instead of
	// failing deep inside the extract path.
	if len(data) > 0 && data[0] != 0x7f {
		return "", fmt.Errorf("cloud-hypervisor binary for %s/%s is a placeholder; run `make download-ch-binaries` in a hypeman checkout or set a custom binary path before using Cloud Hypervisor", version, arch)
	}

	tmpFile, err := os.CreateTemp(extractDir, "cloud-hypervisor-*")
	if err != nil {
		return "", fmt.Errorf("create temp binary: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("write temp binary: %w", err)
	}
	if err := tmpFile.Chmod(0755); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("chmod temp binary: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", fmt.Errorf("close temp binary: %w", err)
	}
	if err := os.Rename(tmpPath, extractPath); err != nil {
		return "", fmt.Errorf("install binary: %w", err)
	}
	cleanupTmp = false

	return extractPath, nil
}

// GetBinaryPath returns path to extracted binary, extracting if needed
func GetBinaryPath(p *paths.Paths, version CHVersion) (string, error) {
	return ExtractBinary(p, version)
}
