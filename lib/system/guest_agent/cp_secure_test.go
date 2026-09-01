package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenGuestPathRejectsFinalSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if f, err := openGuestPath(link, os.O_WRONLY|os.O_TRUNC, 0o600, true); err == nil {
		f.Close()
		t.Fatal("final symlink unexpectedly opened")
	}
	got, _ := os.ReadFile(target)
	if string(got) != "safe" {
		t.Fatalf("target modified: %q", got)
	}
}

func TestOpenGuestPathRejectsIntermediateSymlink(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(dir, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if f, err := openGuestPath(filepath.Join(linkDir, "file"), os.O_CREATE|os.O_WRONLY, 0o600, true); err == nil {
		f.Close()
		t.Fatal("intermediate symlink unexpectedly opened")
	}
	if _, err := os.Stat(filepath.Join(realDir, "file")); !os.IsNotExist(err) {
		t.Fatalf("file created through symlink: %v", err)
	}
}

func TestAtomicGuestFilePreservesDestinationUntilCommit(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "file")
	if err := os.WriteFile(dst, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, _, cleanup, err := openAtomicGuestFile(dst, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	cleanup()
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "original" {
		t.Fatalf("destination changed: %q, %v", got, err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, ".file.firepaas-copy-*"))
	if len(matches) != 0 {
		t.Fatalf("temporary file leaked: %v", matches)
	}
}

func TestAtomicGuestFileReplacesDestinationOnCommit(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(dst, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, commit, cleanup, err := openAtomicGuestFile(dst, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := f.Write([]byte("complete")); err != nil {
		t.Fatal(err)
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "complete" {
		t.Fatalf("destination = %q, %v", got, err)
	}
}

func TestOpenGuestPathCreatesSafeParents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "file")
	f, err := openGuestPath(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "ok" {
		t.Fatalf("got %q, %v", got, err)
	}
}
