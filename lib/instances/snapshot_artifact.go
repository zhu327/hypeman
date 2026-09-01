package instances

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kernel/hypeman/lib/guest"
	"github.com/kernel/hypeman/lib/hypervisor"
)

// SnapshotCompatibilityKey returns the complete restore identity used by the
// public snapshot API. Fields are length-prefixed to avoid ambiguous joins.
func SnapshotCompatibilityKey(meta StoredMetadata) string {
	parts := []string{string(meta.HypervisorType), meta.HypervisorVersion, meta.KernelVersion, meta.Platform}
	var b strings.Builder
	for _, part := range parts {
		fmt.Fprintf(&b, "%d:%s", len(part), part)
	}
	return "v1:" + b.String()
}

func snapshotArtifactSHA256(root string) (string, error) {
	var paths []string
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			paths = append(paths, path)
		}
		return nil
	}); err != nil {
		return "", err
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, path := range paths {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%d:%s:%o:%d:", len(rel), filepath.ToSlash(rel), info.Mode().Perm(), info.Size())
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		_, copyErr := io.Copy(h, f)
		closeErr := f.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// syncAndFreezeGuest flushes and freezes mounted filesystems. The returned
// thaw function uses a cancellation-independent context and is safe to defer.
func syncAndFreezeGuest(ctx context.Context, stored *StoredMetadata) (func() error, error) {
	if stored == nil || stored.SkipGuestAgent {
		return nil, fmt.Errorf("%w: guest agent is required", ErrNotSupported)
	}
	dialer, err := hypervisor.NewVsockDialer(stored.HypervisorType, stored.VsockSocket, stored.VsockCID)
	if err != nil {
		return nil, err
	}
	run := func(runCtx context.Context, command string) error {
		exit, err := guest.ExecIntoInstance(runCtx, dialer, guest.ExecOptions{Command: []string{"sh", "-c", command}, WaitForAgent: 120 * time.Second})
		if err != nil {
			return err
		}
		if exit.Code != 0 {
			return fmt.Errorf("guest command failed with exit %d", exit.Code)
		}
		return nil
	}
	if err := run(ctx, "sync && fsfreeze -f /"); err != nil {
		return nil, fmt.Errorf("freeze guest filesystem: %w", err)
	}
	return func() error {
		thawCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return run(thawCtx, "fsfreeze -u /")
	}, nil
}
