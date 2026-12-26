package feedbuilder

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

func TestBuildRejectsBusyCache(t *testing.T) {
	cfg, cache, dir := fakeSDK(t)
	t.Setenv("PATH", dir)

	cfg.Sources = []Source{{tKeyType: tTypeSDK, tFeedPackages: []any{tKeyTool}}}

	// Use a second path to the same cache, as on a build host with a
	// symlink to a separate volume. Both paths must lock the same inode.
	alias := filepath.Join(dir, "cache")
	if err := os.Symlink(cfg.CacheDir, alias); err != nil {
		t.Fatal(err)
	}

	lock, err := cache.lockBuild()
	if err != nil {
		t.Fatal(err)
	}

	cfg.CacheDir = alias
	for _, opts := range []BuildOptions{
		{Full: true}, {Refresh: true, Only: []string{tTypeSDK}}, {},
	} {
		if err := Build(t.Context(), cfg, opts); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Errorf("expected busy cache for %+v, got %v", opts, err)
		}
	}

	closeQuietly(lock)

	if _, err := os.Stat(filepath.Join(dir, "log")); !os.IsNotExist(err) {
		t.Fatalf("busy build must stop before Docker, stat log: %v", err)
	}

	// An unsuccessful build must release the directory too.
	t.Setenv(sdkTestFail, "compile")

	if err := Build(t.Context(), cfg, BuildOptions{Full: true}); !errors.Is(err, errSDKSource) {
		t.Fatalf("expected SDK failure, got %v", err)
	}

	t.Setenv(sdkTestFail, "")

	if err := Build(t.Context(), cfg, BuildOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := Build(t.Context(), cfg, BuildOptions{Refresh: true, Only: []string{tTypeSDK}}); err != nil {
		t.Fatal(err)
	}
}

func TestBuildRejectsBusyOutput(t *testing.T) {
	cfg, _, dir := fakeSDK(t)
	t.Setenv("PATH", dir)

	cfg.Sources = []Source{{tKeyType: tTypeSDK, tFeedPackages: []any{tKeyTool}}}
	cfg.OutputDir = filepath.Join(dir, "output", "releases")

	lock, err := lockOutput(cfg.OutputDir)
	if err != nil {
		t.Fatal(err)
	}

	before, err := lock.Stat()
	if err != nil {
		t.Fatal(err)
	}

	// A second cache must not allow the same output to be updated while
	// another build is replacing the feed, even after the swap.
	other := *cfg
	other.CacheDir = t.TempDir()

	for _, opts := range []BuildOptions{{Full: true}, {Reindex: true}} {
		if err := Build(t.Context(), &other, opts); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Errorf("expected busy output before swap for %+v, got %v", opts, err)
		}
	}

	if err := swapTree(t.TempDir(), cfg.OutputDir); err != nil {
		t.Fatal(err)
	}

	opts := BuildOptions{Refresh: true, Only: []string{tTypeSDK}}
	if err := Build(t.Context(), &other, opts); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("expected busy output after swap, got %v", err)
	}

	// A separate feed under the same parent can still be built.
	cfg.OutputDir = filepath.Join(dir, "output", "other")
	if err := Build(t.Context(), cfg, BuildOptions{}); err != nil {
		t.Fatal(err)
	}

	closeQuietly(lock)

	if err := Build(t.Context(), &other, BuildOptions{Full: true}); err != nil {
		t.Fatal(err)
	}

	after, err := os.Stat(lock.Name())
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("output lock must persist across builds: %v", err)
	}
}

func TestStaleTopDirs(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for _, dir := range []string{
		"24.10.8", tRel25125, "25.12.6", "25.12.0-rc1",
		"packages-23.05", "packages-24.10", "packages-25.12", "keys",
	} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, file := range []string{"repo.pub", "24.10.7"} { // a file is never a release dir
		if err := os.WriteFile(filepath.Join(root, file), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	layout := Layout{Versions: []string{"24.10.8", "25.12.6"}}

	got := layout.staleTopDirs(root)
	want := []string{"25.12.0-rc1", tRel25125, "packages-23.05"}

	if !slices.Equal(got, want) {
		t.Fatalf("staleTopDirs = %v, want %v", got, want)
	}

	if got := layout.staleTopDirs(filepath.Join(root, "missing")); got != nil {
		t.Fatalf("missing root: %v, want nil", got)
	}
}

func TestWithSnapshotDirsSkipsPruned(t *testing.T) {
	t.Parallel()

	old := map[string]string{
		"25.12.5/targets/ramips/mt7621/packages|amneziawg-tools": "1",
		"25.12.6/targets/ramips/mt7621/packages|amneziawg-tools": "1",
		"packages-25.12/mipsel_24kc/packages|ssclash":            "1",
	}

	got := withSnapshotDirs([]string{tFeedMipsel2512}, old, []string{tRel25125})
	want := []string{"25.12.6/targets/ramips/mt7621/packages", tFeedMipsel2512}

	if !slices.Equal(got, want) {
		t.Fatalf("withSnapshotDirs = %v, want %v", got, want)
	}
}
