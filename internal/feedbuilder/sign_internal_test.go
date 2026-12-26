package feedbuilder

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSignRejectsBusyOutput(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)

	// Model "usign -S -m Packages -s key -x Packages.sig" without real keys.
	if err := writeFile(filepath.Join(dir, "usign"), []byte("#!/bin/sh\nprintf signed > \"$7\"\n"), execPerm); err != nil {
		t.Fatal(err)
	}

	cfg := &Config{
		OutputDir: filepath.Join(dir, "releases"),
		Layout:    Layout{Versions: []string{tRel24107}, DefaultFeed: tFeedPackages},
		Sign:      SignConfig{Enabled: true},
	}

	if err := Sign(t.Context(), cfg); !errors.Is(err, errIndex) {
		t.Fatalf("expected no feed indexes, got %v", err)
	}

	leaf := filepath.Join(cfg.OutputDir, tFeedA53)
	if err := os.MkdirAll(leaf, dirPerm); err != nil {
		t.Fatal(err)
	}

	if err := writeFile(filepath.Join(leaf, opkgIndexName), []byte("Package: example\n"), filePerm); err != nil {
		t.Fatal(err)
	}

	lock, err := lockOutput(cfg.OutputDir)
	if err != nil {
		t.Fatal(err)
	}

	if err := Sign(t.Context(), cfg); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("expected busy output, got %v", err)
	}

	closeQuietly(lock)

	writes := []string{filepath.Join(leaf, "Packages.sig"), filepath.Join(cfg.OutputDir, tRel24107, "add.sh")}
	for _, path := range writes {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("busy sign must leave %s absent, got %v", path, err)
		}
	}

	if err := Sign(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}

	for _, path := range writes {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}

	lock, err = lockOutput(cfg.OutputDir)
	if err != nil {
		t.Fatalf("sign did not release output: %v", err)
	}

	closeQuietly(lock)
}

func TestStageSecretKey(t *testing.T) {
	t.Parallel()

	path, cleanup, err := stageSecretKey(t.Context(), "printf 'SECRET-KEY-CONTENT'")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("staged key unreadable: %v", err)
	}

	if got := string(data); got != "SECRET-KEY-CONTENT\n" {
		t.Errorf("staged key = %q, want the command output with a trailing newline", got)
	}

	// private permissions — the key must not be world-readable
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("staged key mode = %o, want 600", perm)
	}

	cleanup()

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("cleanup did not remove the staged key")
	}
}

func TestUsignStagedKey(t *testing.T) {
	if !usignAvailable() {
		t.Skip("usign not installed")
	}

	dir := t.TempDir()
	secret := filepath.Join(dir, "test.key")
	public := filepath.Join(dir, "test.pub")

	if err := Genkey(t.Context(), secret, public); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TEST_USIGN_KEY", secret)

	staged, cleanup, err := stageSecretKey(t.Context(), `cat "$TEST_USIGN_KEY"`)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	index := filepath.Join(dir, opkgIndexName)
	if err := writeFile(index, []byte("Package: example\n"), filePerm); err != nil {
		t.Fatal(err)
	}

	if err := signIndex(t.Context(), dir, staged); err != nil {
		t.Fatal(err)
	}

	if err := verifyIndex(t.Context(), dir, public); err != nil {
		t.Fatalf("verify signed index: %v", err)
	}

	if err := writeFile(index, []byte("Package: changed\n"), filePerm); err != nil {
		t.Fatal(err)
	}

	if err := verifyIndex(t.Context(), dir, public); err == nil {
		t.Fatal("modified index passed verification")
	}
}

func TestStageSecretKeyFailures(t *testing.T) {
	t.Parallel()

	if _, _, err := stageSecretKey(t.Context(), "exit 3"); err == nil {
		t.Error("expected error when the command exits non-zero")
	}

	if _, _, err := stageSecretKey(t.Context(), "true"); err == nil {
		t.Error("expected error when the command produces no output")
	}
}
