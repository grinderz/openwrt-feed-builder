package feedbuilder

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	sdkTestReleases = "releases"
	sdkTestTargets  = "targets"
	sdkTestImage    = "image"
	sdkTestTag      = "sdk:test"
	sdkTestTools    = "tools"
	sdkTestFail     = "SDK_FAIL"
)

func TestSDKMatrixDefaultsFromGlobalConfig(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Layout:  Layout{Versions: []string{tRel24106, tRel24107}},
		Targets: []string{tTargetMT7621, tTargetFilogic},
	}

	got, err := sdkMatrix(cfg, Source{tKeyType: tTypeSDK})
	if err != nil {
		t.Fatal(err)
	}

	want := []sdkBuild{
		{tRel24106, "ramips", tSubtargetMT7621},
		{tRel24106, tTargetMediatek, tSubtargetFilogic},
		{tRel24107, "ramips", tSubtargetMT7621},
		{tRel24107, tTargetMediatek, tSubtargetFilogic},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d: got %v, want %v", i, got[i], want[i])
		}
	}
}

func TestSDKMatrixPerSourceOverride(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Layout:  Layout{Versions: []string{tRel24106, tRel24107}},
		Targets: []string{tTargetMT7621},
	}
	src := Source{
		tKeyType:        tTypeSDK,
		sdkTestReleases: []any{tRel24107},
		sdkTestTargets:  []any{tTargetFilogic},
	}

	got, err := sdkMatrix(cfg, src)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 || got[0] != (sdkBuild{tRel24107, tTargetMediatek, tSubtargetFilogic}) {
		t.Fatalf("got %v", got)
	}
}

func TestSDKMatrixRejectsPartialTarget(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Layout:  Layout{Versions: []string{tRel24107}},
		Targets: []string{tSubtargetMT7621}, // valid as a global filter, unusable for the SDK
	}
	if _, err := sdkMatrix(cfg, Source{tKeyType: tTypeSDK}); err == nil {
		t.Fatal("expected an error for a target without a subtarget")
	}
}

func TestSDKRejectsAmbiguousInputs(t *testing.T) {
	t.Parallel()

	cfg := &Config{Layout: Layout{Versions: []string{tRel24107}}, Targets: []string{tTargetFilogic}}
	for _, src := range []Source{
		{"builder": "src"},
		{"buildroot": "another-project"},
		{sdkTestImage: "-x"},
		{sdkTestImage: sdkTestTag, sdkTestTargets: []any{tTargetFilogic, tTargetMT7621}},
		{sdkTestTargets: []any{"../filogic"}},
		{sdkTestReleases: []any{"../other"}},
		{sdkTestReleases: []any{tRel24106}},
		{sdkTestImage: sdkTestTag, sdkTestReleases: tRel24106},
		{sdkTestImage: sdkTestTag, sdkTestTargets: tTargetMT7621},
		{sdkTestReleases: []any{}},
		{sdkTestTargets: nil},
		{tFeedPackages: []any{"../outside"}},
	} {
		if _, ok := src[tFeedPackages]; !ok {
			src[tFeedPackages] = []any{"example"}
		}

		if _, err := sdkPlanSource(cfg, src); !errors.Is(err, errSDKSource) {
			t.Errorf("expected SDK configuration error for %v, got %v", src, err)
		}
	}
}

// Exercise the real docker argument list without a daemon. Only this stub
// is on PATH, so an accidental Make or GitHub CLI call also fails the test.
func fakeSDK(t *testing.T) (*Config, *Cache, string) {
	t.Helper()

	const script = `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$SDK_DIR/log"
case "$1" in
pull) ;;
image) echo "sha256:test" ;;
run)
    [ "$3" = --cidfile ]
    [ "$5" = --name ] && [ "$9" = "$6:/builder" ] || exit 3
    [ "${SDK_FAIL:-}" != no-id ] || exit 125
    echo sample-id > "$4"
    /bin/cat > "$SDK_DIR/feeds"
    [ -z "${SDK_FAIL:-}" ]
    ;;
cp)
    [ "$2" = sample-id:/builder/bin/. ]
    /bin/cp "$SDK_DIR"/*.ipk "$3/"
    ;;
rm) [ "$*" = "rm -f -v sample-id" ] ;;
*) exit 42 ;;
esac
`

	dir := t.TempDir()
	t.Setenv("SDK_DIR", dir)
	t.Setenv(sdkTestFail, "")
	t.Setenv(envGitHubToken, "")

	if err := writeFile(filepath.Join(dir, "docker"), []byte(script), execPerm); err != nil {
		t.Fatal(err)
	}

	for _, pkg := range []string{tDepKmodTun, tKeyTool, tDepLibc} {
		control := "Package: " + pkg + "\nVersion: 1.0-1\nArchitecture: " + tArchA53 + "\n"
		if err := buildIPK(filepath.Join(dir, pkg+".ipk"), control, nil, tInstallX, execPerm, []byte("test")); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &Config{
		BaseDir: dir, CacheDir: t.TempDir(), OutputDir: t.TempDir(),
		Layout: Layout{Versions: []string{tRel24107}}, Targets: []string{tTargetFilogic},
	}

	cache, err := newCache(cfg.CacheDir, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	return cfg, cache, dir
}

func sdkRecorded(t *testing.T, dir, file string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestSDKNameConflict(t *testing.T) {
	_, _, dir := fakeSDK(t)
	t.Setenv("PATH", dir)
	t.Setenv(sdkTestFail, "no-id")

	group := sdkGroup{image: sdkTestTag, build: sdkBuild{tRel24107, tTargetMediatek, tSubtargetFilogic}}
	err := group.compile(t.Context(), t.TempDir(), nil, []string{tKeyTool})
	log := sdkRecorded(t, dir, "log")
	_, after, _ := strings.Cut(log, "--name ")
	name, _, _ := strings.Cut(after, " ")

	if !strings.HasPrefix(name, "openwrt-feed-sdk-") || err == nil ||
		!strings.Contains(err.Error(), "docker container inspect "+name) {
		t.Fatalf("expected inspection hint for %q, got %v", name, err)
	}

	if !strings.HasSuffix(log, " sdk tool\n") {
		t.Fatalf("unexpected Docker commands after a failed run without an ID:\n%s", log)
	}
}

func TestSDKBatchAndRefresh(t *testing.T) {
	cfg, cache, dir := fakeSDK(t)
	t.Setenv("PATH", dir)

	const feed = "src-git custom https://example.org/repo.git;branch"

	sources := []Source{
		{tKeyType: tTypeSDK, tKeyName: "module", tFeedPackages: []any{tDepKmodTun}, "feeds": []any{feed}},
		{
			tKeyType: tTypeSDK, tKeyName: tKeyTool, tFeedPackages: []any{tKeyTool},
			"feeds": []any{feed, "src-link local /sources"},
		},
	}

	pkgs, failures := sdkCollect(t.Context(), cfg, cache, sources)
	if failures != 0 || len(pkgs) != 2 || pkgs[0].kmodVersion != tRel24107 || pkgs[1].kmodVersion != "" ||
		pkgs[0].sourceTarget != tTargetFilogic || pkgs[1].branch != tBranch24 {
		t.Fatalf("unexpected routing %+v, failures %d", pkgs, failures)
	}

	log := sdkRecorded(t, dir, "log")
	if !strings.Contains(log, "pull quay.io/openwrt/sdk:mediatek-filogic-v24.10.7") ||
		strings.Count(log, "run --pull=never") != 1 || !strings.Contains(log, "openwrt-feed-sdk-") ||
		!strings.Contains(log, "sdk kmod-tun tool\n") || !strings.HasSuffix(log, "rm -f -v sample-id\n") {
		t.Fatalf("unexpected commands:\n%s", log)
	}

	if got := sdkRecorded(t, dir, "feeds"); got != feed+"\nsrc-link local /sources\n" {
		t.Fatalf("unexpected feed lines %q", got)
	}

	if _, failures = sdkCollect(t.Context(), cfg, cache, sources); failures != 0 || sdkRecorded(t, dir, "log") != log {
		t.Fatal("complete cache should skip Docker")
	}

	if err := os.Remove(pkgs[0].path); err != nil {
		t.Fatal(err)
	}

	if _, failures = sdkCollect(t.Context(), cfg, cache, sources); failures != 0 ||
		strings.Count(sdkRecorded(t, dir, "log"), "sdk kmod-tun tool\n") != 2 {
		t.Fatal("partial cache missed the other source's packages and feeds")
	}

	sources[0]["feeds"] = []any{"src-link alternate /alternate"}

	updated, failures := sdkCollect(t.Context(), cfg, cache, sources)
	if failures != 0 || len(updated) != 2 || updated[1].path == pkgs[1].path {
		t.Fatal("changing one source's feed must invalidate the entire batch")
	}

	// A failure in the last member must leave every earlier member intact.
	old := filepath.Join(filepath.Dir(updated[0].path), "old")
	if err := writeFile(old, nil, filePerm); err != nil {
		t.Fatal(err)
	}

	cache.refresh = true

	if err := os.Remove(filepath.Join(dir, tKeyTool+".ipk")); err != nil {
		t.Fatal(err)
	}

	pkgs, failures = sdkCollect(t.Context(), cfg, cache, sources)
	if failures != 2 || len(pkgs) != 2 {
		t.Fatal("failed harvest should keep the previous complete cache")
	}

	if _, err := os.Stat(old); err != nil {
		t.Fatal("failed harvest replaced the first member")
	}
}

func TestSDKLocalImageAndPackages(t *testing.T) {
	cfg, cache, dir := fakeSDK(t)
	t.Setenv("PATH", dir)

	local := filepath.Join(dir, "local", tKeyTool)
	if err := os.MkdirAll(local, dirPerm); err != nil {
		t.Fatal(err)
	}

	src := Source{
		tKeyType: tTypeSDK, sdkTestImage: "custom:patched", "local_packages": "local",
		"release_bound": true, tFeedPackages: []any{tKeyTool},
	}

	pkgs, failures := sdkCollect(t.Context(), cfg, cache, []Source{src})
	if failures != 0 || len(pkgs) != 1 || pkgs[0].kmodVersion != tRel24107 {
		t.Fatalf("unexpected packages %+v, failures %d", pkgs, failures)
	}

	log := sdkRecorded(t, dir, "log")
	if !strings.HasPrefix(log, "image inspect ") || !strings.Contains(log, "custom:patched") ||
		!strings.Contains(log, local+":/builder/package/tool:ro") {
		t.Fatalf("unexpected local build:\n%s", log)
	}

	src[sdkTestImage] = "custom:updated"
	if _, failures = sdkCollect(t.Context(), cfg, cache, []Source{src}); failures != 0 ||
		!strings.Contains(sdkRecorded(t, dir, "log"), "custom:updated") {
		t.Fatal("changing the image reused the other SDK's cache")
	}
}

func TestSDKOnlyRefreshUpdatesWholeBatch(t *testing.T) {
	cfg, _, dir := fakeSDK(t)
	t.Setenv("PATH", dir)

	cfg.Layout.DefaultFeed = tFeedPackages
	cfg.Sources = []Source{
		{tKeyType: tTypeSDK, tKeyName: tKeyTool, tFeedPackages: []any{tKeyTool}},
		{tKeyType: tTypeSDK, tKeyName: sdkTestTools, tFeedPackages: []any{sdkTestTools}},
	}

	writePackage := func(pkg, payload string) {
		t.Helper()

		control := "Package: " + pkg + "\nVersion: 1.0-1\nArchitecture: " + tArchA53 + "\n"
		if err := buildIPK(filepath.Join(dir, pkg+".ipk"), control, nil, tInstallX, execPerm, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}

	writePackage(sdkTestTools, "sibling")

	if err := Build(t.Context(), cfg, BuildOptions{}); err != nil {
		t.Fatal(err)
	}

	// A local edit can change the bytes without changing the package version.
	writePackage(tKeyTool, "updated")

	want, err := sha256File(filepath.Join(dir, tKeyTool+".ipk"))
	if err != nil {
		t.Fatal(err)
	}

	check := func() {
		t.Helper()

		name := pkgFileName(formatIPK, tKeyTool, "1.0-1", tArchA53)
		if got, err := sha256File(filepath.Join(cfg.OutputDir, tFeedA53, name)); err != nil || got != want {
			t.Fatalf("refreshed tool: got %q, %v, want %q", got, err, want)
		}
	}

	// Neither an invalid unselected source nor a separate image should
	// interfere. The overlapping "tools" prefix belongs to the sibling.
	all := cfg.Sources
	cfg.Sources = append(cfg.Sources,
		Source{tKeyType: tTypeSDK, tKeyName: "invalid"},
		Source{tKeyType: tTypeSDK, sdkTestImage: "other:image", tFeedPackages: []any{"other"}},
	)

	opts := BuildOptions{Full: true, Refresh: true, Only: []string{tKeyTool}}
	if err := Build(t.Context(), cfg, opts); err != nil {
		t.Fatal(err)
	}

	check()

	if got := snapshotVersions(cfg.OutputDir); len(got) != 1 {
		t.Fatalf("--only returned other packages: %v", got)
	}

	cfg.Sources = all
	if err := Build(t.Context(), cfg, BuildOptions{}); err != nil {
		t.Fatal(err)
	}

	check()

	log := sdkRecorded(t, dir, "log")
	if strings.Count(log, "sdk tool tools\n") != 2 || strings.Count(log, "run --pull=never") != 2 {
		t.Fatalf("expected one initial and one refreshed group build:\n%s", log)
	}
}

func TestSDKFullBuildKeepsFeedOnFailure(t *testing.T) {
	cfg, cache, dir := fakeSDK(t)
	t.Setenv("PATH", dir)

	cfg.Sources = []Source{{tKeyType: tTypeSDK, tFeedPackages: []any{tKeyTool}}}
	if _, failures := sdkCollect(t.Context(), cfg, cache, cfg.Sources); failures != 0 {
		t.Fatal("could not warm SDK cache")
	}

	if err := writeFile(filepath.Join(cfg.OutputDir, "previous"), []byte("ok"), filePerm); err != nil {
		t.Fatal(err)
	}

	t.Setenv(sdkTestFail, "1")

	if err := Build(t.Context(), cfg, BuildOptions{Full: true, Refresh: true}); !errors.Is(err, errSDKSource) {
		t.Fatalf("full build must fail even with a cached package, got %v", err)
	}

	if sdkRecorded(t, cfg.OutputDir, "previous") != "ok" {
		t.Fatal("previous feed changed")
	}

	if !strings.HasSuffix(sdkRecorded(t, dir, "log"), "rm -f -v sample-id\n") {
		t.Fatal("failed SDK container left behind")
	}

	// A scalar must never silently select the global target and warm cache.
	cfg.Sources[0][sdkTestTargets] = tTargetMT7621
	if err := Build(t.Context(), cfg, BuildOptions{Full: true}); !errors.Is(err, errSDKSource) {
		t.Fatalf("invalid SDK target should abort the full build, got %v", err)
	}

	if sdkRecorded(t, cfg.OutputDir, "previous") != "ok" {
		t.Fatal("invalid configuration replaced the previous feed")
	}
}

func TestSDKHarvestFormatAndCache(t *testing.T) {
	t.Parallel()
	tmpDir, dir := t.TempDir(), filepath.Join(t.TempDir(), "cache")

	const file = "kmod-test-6.12.94.1.0-r1.apk"
	if err := copyFile(filepath.Join("testdata", file), filepath.Join(tmpDir, file)); err != nil {
		t.Fatal(err)
	}

	plan := sdkPlan{includes: []string{"kmod-*"}}
	if err := plan.storeBuild(tmpDir, dir, tRel24107, nil); !errors.Is(err, errSDKSource) {
		t.Fatalf("expected SDK format mismatch, got %v", err)
	}

	if err := plan.storeBuild(tmpDir, dir, tRel25125, nil); err != nil {
		t.Fatal(err)
	}

	if len(sdkCachedFiles(dir)) != 1 {
		t.Fatal("missing cached APK")
	}

	if err := os.Remove(filepath.Join(dir, file)); err != nil {
		t.Fatal(err)
	}

	if len(sdkCachedFiles(dir)) != 0 {
		t.Fatal("incomplete SDK output reused")
	}
}

func TestSDKFullBuildRejectsPartialOutput(t *testing.T) {
	cfg, _, dir := fakeSDK(t)
	t.Setenv("PATH", dir)

	source := Source{tKeyType: tTypeSDK, tFeedPackages: []any{tDepKmodTun, tKeyTool}}
	cfg.Sources = []Source{source}

	if err := os.Remove(filepath.Join(dir, tDepKmodTun+".ipk")); err != nil {
		t.Fatal(err)
	}

	if err := Build(t.Context(), cfg, BuildOptions{Full: true}); !errors.Is(err, errSDKSource) {
		t.Fatalf("missing kernel module should fail a full build, got %v", err)
	}

	source[tFeedPackages] = []any{"too", tKeyTool}

	if err := Build(t.Context(), cfg, BuildOptions{Full: true}); !errors.Is(err, errSDKSource) {
		t.Fatalf("one output cannot satisfy both requested prefixes, got %v", err)
	}

	source["include"] = []any{tKeyTool}

	if err := Build(t.Context(), cfg, BuildOptions{Full: true}); err != nil {
		t.Fatalf("explicit subset should be allowed: %v", err)
	}
}
