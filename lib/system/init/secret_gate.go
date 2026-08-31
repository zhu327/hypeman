package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/kernel/hypeman/lib/vmconfig"
)

const (
	secretGatePollInterval = 50 * time.Millisecond
	secretGateDefaultWait  = 60 * time.Second
	// Exit code for delivery-gate failures (mirrors docker run's 125
	// "container-level failure"; the host surfaces it via the exit sentinel).
	secretGateExitCode = 125
)

var envKeyNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// mountSecretDir mounts a tmpfs at dir (mode 0700) to receive secret files.
//
// It must run BEFORE the guest agent starts: the agent writes delivered
// files into dir over vsock, and if the tmpfs were mounted later those
// writes would land on the overlay disk and be shadowed by the mount.
func mountSecretDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("secret delivery dir is empty")
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("secret delivery dir %q is not absolute", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	if err := syscall.Mount("none", dir, "tmpfs", 0, "mode=0700"); err != nil {
		return fmt.Errorf("mount tmpfs at %s: %w", dir, err)
	}
	return nil
}

// gateOnSecretDelivery blocks until the release marker appears in the secret
// dir, then consumes the delivered files: with ExportAsEnv each regular file
// is read (name = env key, content = value) and every file is unlinked so the
// secrets stay one-shot. Failures (timeout, unreadable files) return an
// error; the caller must power off without starting the entrypoint.
func gateOnSecretDelivery(sd *vmconfig.SecretDelivery) (map[string]string, error) {
	if sd == nil {
		return nil, nil
	}
	if !strings.HasPrefix(sd.MarkerFile, strings.TrimSuffix(sd.Dir, "/")+"/") {
		return nil, fmt.Errorf("marker %s must live inside secret dir %s so consumption can unlink it", sd.MarkerFile, sd.Dir)
	}
	timeout := time.Duration(sd.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = secretGateDefaultWait
	}
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(sd.MarkerFile); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("stat marker %s: %w", sd.MarkerFile, err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out after %s waiting for secret marker %s", timeout, sd.MarkerFile)
		}
		time.Sleep(secretGatePollInterval)
	}

	env := map[string]string{}
	entries, err := os.ReadDir(sd.Dir)
	if err != nil {
		return nil, fmt.Errorf("read secret dir %s: %w", sd.Dir, err)
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(sd.Dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("read secret file %s: %w", e.Name(), err)
		}
		if sd.ExportAsEnv {
			if !envKeyNameRe.MatchString(e.Name()) {
				return nil, fmt.Errorf("secret file name %q is not a valid environment variable name", e.Name())
			}
			env[e.Name()] = string(data)
		}
	}
	// Consume: unlink every entry (files and the marker) so the values exist
	// only in this process's memory.
	for _, e := range entries {
		if err := os.Remove(filepath.Join(sd.Dir, e.Name())); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("unlink secret file %s: %w", e.Name(), err)
		}
	}
	return env, nil
}

// secretEnvPairs renders the consumed secret env as KEY=VALUE pairs that can
// be appended to the entrypoint environment.
func secretEnvPairs(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	pairs := make([]string, 0, len(env))
	for k, v := range env {
		pairs = append(pairs, fmt.Sprintf("%s=%s", k, v))
	}
	return pairs
}
