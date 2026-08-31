package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kernel/hypeman/lib/vmconfig"
)

func TestGateOnSecretDeliveryNilPolicy(t *testing.T) {
	env, err := gateOnSecretDelivery(nil)
	if err != nil {
		t.Fatalf("nil policy must be a no-op, got %v", err)
	}
	if env != nil {
		t.Fatalf("nil policy must return nil env, got %v", env)
	}
}

func TestGateOnSecretDeliveryConsumesFiles(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, ".delivered")
	secretDir := filepath.Join(dir, "secrets")
	marker = filepath.Join(secretDir, ".delivered")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, "API_KEY"), []byte("s3cr3t"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o400); err != nil {
		t.Fatal(err)
	}

	env, err := gateOnSecretDelivery(&vmconfig.SecretDelivery{
		Dir:            secretDir,
		MarkerFile:     marker,
		ExportAsEnv:    true,
		TimeoutSeconds: 2,
	})
	if err != nil {
		t.Fatalf("gate failed: %v", err)
	}
	if got := env["API_KEY"]; got != "s3cr3t" {
		t.Fatalf("want API_KEY=s3cr3t, got %q", got)
	}
	// Files must be consumed (unlinked).
	if _, err := os.Stat(filepath.Join(secretDir, "API_KEY")); !os.IsNotExist(err) {
		t.Fatalf("secret file must be unlinked after consumption, stat err=%v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("marker must be unlinked after consumption, stat err=%v", err)
	}
}

func TestGateOnSecretDeliveryNoExportKeepsNames(t *testing.T) {
	dir := t.TempDir()
	secretDir := filepath.Join(dir, "secrets")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A file name that is not a valid env key: allowed when ExportAsEnv is
	// off, still consumed.
	if err := os.WriteFile(filepath.Join(secretDir, "key-with-dash"), []byte("v"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, ".delivered"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	env, err := gateOnSecretDelivery(&vmconfig.SecretDelivery{
		Dir:            secretDir,
		MarkerFile:     filepath.Join(secretDir, ".delivered"),
		ExportAsEnv:    false,
		TimeoutSeconds: 2,
	})
	if err != nil {
		t.Fatalf("gate failed: %v", err)
	}
	if len(env) != 0 {
		t.Fatalf("ExportAsEnv=false must not produce env, got %v", env)
	}
}

func TestGateOnSecretDeliveryRejectsInvalidEnvName(t *testing.T) {
	dir := t.TempDir()
	secretDir := filepath.Join(dir, "secrets")
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, "not-a-valid-env!"), []byte("v"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, ".delivered"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := gateOnSecretDelivery(&vmconfig.SecretDelivery{
		Dir:            secretDir,
		MarkerFile:     filepath.Join(secretDir, ".delivered"),
		ExportAsEnv:    true,
		TimeoutSeconds: 2,
	}); err == nil {
		t.Fatal("invalid env name with ExportAsEnv must fail the gate")
	}
}

func TestGateOnSecretDeliveryTimeout(t *testing.T) {
	dir := t.TempDir()
	start := time.Now()
	if _, err := gateOnSecretDelivery(&vmconfig.SecretDelivery{
		Dir:            dir,
		MarkerFile:     filepath.Join(dir, ".delivered"), // never written, inside dir
		ExportAsEnv:    true,
		TimeoutSeconds: 1,
	}); err == nil {
		t.Fatal("missing marker must time out")
	}
	// Marker outside Dir must be rejected (it would never be consumed).
	if _, err := gateOnSecretDelivery(&vmconfig.SecretDelivery{
		Dir:            filepath.Join(dir, "s"),
		MarkerFile:     filepath.Join(dir, "elsewhere"),
		TimeoutSeconds: 1,
	}); err == nil {
		t.Fatal("marker outside secret dir must be rejected")
	}
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Fatalf("gate returned too early (%s); must honor timeout", elapsed)
	}
}
