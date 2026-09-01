package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// openGuestPath resolves an absolute guest path one component at a time and
// refuses every symlink. Keeping directory file descriptors open also closes
// the check/use race that exists with Lstat followed by Open.
func openGuestPath(path string, flags int, mode fs.FileMode, createParents bool) (*os.File, error) {
	dirfd, name, clean, err := openGuestParent(path, createParents)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dirfd)
	fd, err := unix.Openat(dirfd, name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(mode.Perm()))
	if err != nil {
		return nil, fmt.Errorf("open final path without symlinks: %w", err)
	}
	return os.NewFile(uintptr(fd), clean), nil
}

// openAtomicGuestFile creates a temporary regular file next to path. commit
// atomically replaces path only after the complete stream has been received;
// cleanup leaves an existing destination untouched.
func openAtomicGuestFile(path string, mode fs.FileMode) (file *os.File, commit func() error, cleanup func(), err error) {
	dirfd, name, clean, err := openGuestParent(path, true)
	if err != nil {
		return nil, nil, nil, err
	}
	var st unix.Stat_t
	if statErr := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); statErr == nil {
		if st.Mode&unix.S_IFMT != unix.S_IFREG {
			unix.Close(dirfd)
			return nil, nil, nil, fmt.Errorf("destination is not a regular file")
		}
	} else if !errors.Is(statErr, unix.ENOENT) {
		unix.Close(dirfd)
		return nil, nil, nil, fmt.Errorf("inspect destination: %w", statErr)
	}

	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		unix.Close(dirfd)
		return nil, nil, nil, fmt.Errorf("generate temporary name: %w", err)
	}
	tempName := "." + name + ".firepaas-copy-" + hex.EncodeToString(random[:])
	fd, err := unix.Openat(dirfd, tempName, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(mode.Perm()))
	if err != nil {
		unix.Close(dirfd)
		return nil, nil, nil, fmt.Errorf("create temporary file: %w", err)
	}
	file = os.NewFile(uintptr(fd), clean)
	committed := false
	cleanup = func() {
		_ = file.Close()
		if !committed {
			_ = unix.Unlinkat(dirfd, tempName, 0)
		}
		_ = unix.Close(dirfd)
	}
	commit = func() error {
		if err := file.Sync(); err != nil {
			return fmt.Errorf("sync temporary file: %w", err)
		}
		if err := file.Close(); err != nil {
			return fmt.Errorf("close temporary file: %w", err)
		}
		if err := unix.Renameat(dirfd, tempName, dirfd, name); err != nil {
			return fmt.Errorf("replace destination: %w", err)
		}
		committed = true
		return nil
	}
	return file, commit, cleanup, nil
}

func ensureGuestDir(path string, mode fs.FileMode) error {
	dirfd, name, _, err := openGuestParent(path, true)
	if err != nil {
		return err
	}
	defer unix.Close(dirfd)
	if err := unix.Mkdirat(dirfd, name, uint32(mode.Perm())); err != nil && !errors.Is(err, unix.EEXIST) {
		return err
	}
	fd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open directory without symlinks: %w", err)
	}
	return unix.Close(fd)
}

func openGuestParent(path string, createParents bool) (int, string, string, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) || clean == "/" {
		return -1, "", "", fmt.Errorf("path must be an absolute file path")
	}
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	dirfd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", "", err
	}
	for _, part := range parts[:len(parts)-1] {
		next, openErr := unix.Openat(dirfd, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(openErr, unix.ENOENT) && createParents {
			if err := unix.Mkdirat(dirfd, part, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
				unix.Close(dirfd)
				return -1, "", "", fmt.Errorf("create parent %q: %w", part, err)
			}
			next, openErr = unix.Openat(dirfd, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		}
		if openErr != nil {
			unix.Close(dirfd)
			return -1, "", "", fmt.Errorf("open parent %q without symlinks: %w", part, openErr)
		}
		unix.Close(dirfd)
		dirfd = next
	}
	return dirfd, parts[len(parts)-1], clean, nil
}
