package feedbuilder

// A type: sdk source builds packages in Docker. All sources using the same
// release, target/subtarget, image and local package directory share one
// compile. The union of packages is compiled once with the merged feeds,
// and each source selects its own files from the result.
//
// Routing: kmods carry an exact kernel dependency and land under their
// release's <release>/targets/<t>/<st>/kmods/<kernel>/; plain userspace is
// ABI-stable within the branch and goes into the shared
// packages-<branch>/<arch>/ feed, visible to every point release.
// `release_bound: true` pins the userspace to the built release too (into its
// targets/<t>/<st>/packages/) — for tools that must ship in lockstep with
// their kmod.
//
// `include:` / `exclude:` globs (on the built Package name) select which of
// the harvested package files each source keeps. By default the longest
// matching prefix among requested packages selects the source. This includes
// subpackages while excluding dependencies and unrelated outputs.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const sdkStagePrefix = ".sdk-"

var (
	sdkTargetRE  = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)
	sdkPackageRE = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_+.-]*$`)
)

type sdkBuild struct {
	release, target, subtarget string
}

func (b sdkBuild) String() string {
	return fmt.Sprintf("%s %s/%s", b.release, b.target, b.subtarget)
}

// sdkMatrix expands the release × target combinations one sdk source builds.
// Defaults come from the global config (layout.version and targets); entries
// must be full "target/subtarget" pairs since the SDK needs both.
func sdkMatrix(cfg *Config, src Source) ([]sdkBuild, error) {
	releases := src.strSlice("releases")
	if _, specified := src["releases"]; !specified {
		releases = cfg.Layout.Versions
	} else if len(releases) == 0 {
		return nil, fmt.Errorf("%w: releases must be a nonempty list", errSDKSource)
	}

	targets := src.strSlice("targets")
	if _, specified := src["targets"]; !specified {
		targets = cfg.Targets
	} else if len(targets) == 0 {
		return nil, fmt.Errorf("%w: targets must be a nonempty list", errSDKSource)
	}

	var out []sdkBuild

	for _, release := range releases {
		if !releaseRE.MatchString(release) || !slices.Contains(cfg.Layout.Versions, release) {
			return nil, fmt.Errorf("%w needs a point release listed in layout.version, got %q", errSDKSource, release)
		}

		for _, t := range targets {
			segs := strings.Split(strings.Trim(t, "/"), "/")
			if len(segs) != targetPathSegments || !sdkTargetRE.MatchString(segs[0]) || !sdkTargetRE.MatchString(segs[1]) {
				return nil, fmt.Errorf("%w needs full \"target/subtarget\" entries "+
					"(the SDK is target-specific), got %q — set a `targets:` list on the source", errSDKSource, t)
			}

			out = append(out, sdkBuild{release, segs[0], segs[1]})
		}
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("%w has no release/target combinations; set "+
			"layout.version and targets in the config, or `releases:`/`targets:` on the source", errSDKSource)
	}

	return out, nil
}

// sdkPlan is one validated sdk source, ready to be batched into builds.
type sdkPlan struct {
	name          string
	selected      bool   // --only selects output, never changes the batch
	image         string // empty selects the official SDK for each release and target
	localPackages string
	releaseBound  bool // pin userspace to the built release too (kmods always are)
	pkgs          []string
	includes      []string
	excludes      []string
	feeds         []string
	builds        []sdkBuild
	feedOverride  string
}

func sdkPlanSource(cfg *Config, src Source) (*sdkPlan, error) {
	// Never silently switch a custom SDK to the official kernel ABI.
	for _, key := range []string{"buildroot", "builder", "make", "artifacts_dir"} {
		if _, ok := src[key]; ok {
			return nil, fmt.Errorf("%w: remove %q and set image for a custom SDK", errSDKSource, key)
		}
	}

	pkgs := src.strSlice("packages")
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("%w needs a `packages:` list", errSDKSource)
	}

	for _, pkg := range pkgs {
		if !sdkPackageRE.MatchString(pkg) {
			return nil, fmt.Errorf("%w: invalid package name %q", errSDKSource, pkg)
		}
	}

	builds, err := sdkMatrix(cfg, src)
	if err != nil {
		return nil, err
	}

	image := src.strOr("image", "")
	if _, specified := src["image"]; specified {
		if image == "" || strings.HasPrefix(image, "-") || strings.ContainsAny(image, " \t\n\r") || len(builds) != 1 {
			return nil, fmt.Errorf("%w: set image to one Docker image and select exactly one release and target", errSDKSource)
		}
	}

	local := src.strOr("local_packages", "")
	if local != "" && !filepath.IsAbs(local) {
		local = filepath.Join(cfg.BaseDir, local)
	}

	return &sdkPlan{
		name:          src.strOr("name", "sdk"),
		image:         image,
		localPackages: local,
		releaseBound:  src.boolOr("release_bound", false),
		pkgs:          pkgs,
		includes:      src.strSlice("include"),
		excludes:      src.strSlice("exclude"),
		feeds:         src.strSlice("feeds"),
		builds:        builds,
		feedOverride:  src.strOr("feed", ""),
	}, nil
}

type sdkGroup struct {
	build                sdkBuild
	image, localPackages string
}

// Always compile the same set of packages and feeds, even when only one
// member's cache is missing. A package may depend on another member's feed.
type sdkBatch struct {
	sdkGroup

	members     []*sdkPlan
	feeds, pkgs []string
}

func (group sdkGroup) batch(members []*sdkPlan) sdkBatch {
	batch := sdkBatch{sdkGroup: group, members: members}
	for _, plan := range members {
		for _, feed := range plan.feeds {
			if !slices.Contains(batch.feeds, feed) {
				batch.feeds = append(batch.feeds, feed)
			}
		}

		for _, pkg := range plan.pkgs {
			if !slices.Contains(batch.pkgs, pkg) {
				batch.pkgs = append(batch.pkgs, pkg)
			}
		}
	}

	return batch
}

// Every member's output depends on the entire batch and its own selection.
// Use --refresh after updating a local tree, a remote feed or an image tag.
func (batch *sdkBatch) cacheDir(cache *Cache) string {
	build := batch.build
	key := sha256.New()
	// Older caches could credit a single output to overlapping prefixes.
	_, _ = fmt.Fprintf(key, "v2 %q", [][]string{
		{batch.image, batch.localPackages, build.target, build.subtarget}, batch.feeds, batch.pkgs,
	})

	for _, plan := range batch.members {
		_, _ = fmt.Fprintf(key, "%q", [][]string{{plan.name}, plan.pkgs, plan.includes, plan.excludes})
	}

	return filepath.Join(cache.dir, "sdk", "batch", hex.EncodeToString(key.Sum(nil)),
		build.release, build.target+"-"+build.subtarget)
}

func sdkMemberDir(dir string, index int) string {
	return filepath.Join(dir, fmt.Sprintf("source-%d", index))
}

// sdkCollect builds the groups containing selected sources and returns their
// package files as collected packages (paths point into the cache's sdk/
// directory). The second return value counts sources that failed (bad config,
// failed compile, nothing harvested). Incremental builds can keep a previous
// batch, while --full aborts if a selected SDK source failed.
func sdkCollect(ctx context.Context, cfg *Config, cache *Cache, srcs []Source, only ...string) ([]collectedPkg, int) {
	failures := 0

	var plans []*sdkPlan

	for _, src := range srcs {
		selected := len(only) == 0 || onlyMatch(only, "sdk", src.strOr("name", ""))

		plan, err := sdkPlanSource(cfg, src)
		if err != nil {
			if !selected {
				continue
			}

			failures++

			warnf("%s: skipped: %v", src.strOr("name", "sdk"), err)

			continue
		}

		plan.selected = selected
		plans = append(plans, plan)
	}

	groups := map[sdkGroup][]*sdkPlan{}

	var order []sdkGroup

	for _, plan := range plans {
		for _, b := range plan.builds {
			key := sdkGroup{build: b, image: plan.image, localPackages: plan.localPackages}
			if _, ok := groups[key]; !ok {
				order = append(order, key)
			}

			groups[key] = append(groups[key], plan)
		}
	}

	failed := map[*sdkPlan]bool{}

	var out []collectedPkg

	for _, grp := range order {
		if !slices.ContainsFunc(groups[grp], func(plan *sdkPlan) bool { return plan.selected }) {
			continue
		}

		batch := grp.batch(groups[grp])
		dir := batch.cacheDir(cache)
		cache.mark(dir)
		err := batch.run(ctx, dir, cache.refresh)

		for index, plan := range batch.members {
			if !plan.selected {
				continue
			}

			files := sdkCachedFiles(sdkMemberDir(dir, index))

			if err != nil {
				failed[plan] = true
				warnf("%s: failed (%s): %v", plan.name, grp.build, err)

				if len(files) > 0 {
					warnf("%s: keeping previous cached build (%s)", plan.name, grp.build)
				}
			}

			if len(files) == 0 {
				failed[plan] = true
			}

			for _, file := range files {
				fields, _, err := readPkgFields(file)
				if err != nil {
					failed[plan] = true
					warnf("%s: unreadable cached SDK package: %v", plan.name, err)

					continue
				}

				pin := ""
				if plan.releaseBound || isKmod(fields) {
					pin = grp.build.release
				}

				out = append(out, collectedPkg{
					url: "sdk://" + plan.name + "/" + grp.build.release + "/" +
						grp.build.target + "/" + grp.build.subtarget + "/" + filepath.Base(file),
					path:         file,
					feedOverride: plan.feedOverride,
					sourceTarget: grp.build.target + "/" + grp.build.subtarget,
					kmodVersion:  pin,
					branch:       releaseBranch(grp.build.release),
				})
			}
		}
	}

	return out, failures + len(failed)
}

// A marker alone cannot distinguish a complete cached build from one
// whose packages were subsequently removed.
func sdkCachedFiles(dir string) []string {
	marker, err := os.ReadFile(filepath.Join(dir, ".done"))
	if err != nil {
		return nil
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	var files []string

	for _, entry := range entries {
		if entry.Type().IsRegular() && (strings.HasSuffix(entry.Name(), ".ipk") || strings.HasSuffix(entry.Name(), ".apk")) {
			files = append(files, filepath.Join(dir, entry.Name()))
		}
	}

	if string(marker) != fmt.Sprintln(len(files)) {
		return nil
	}

	return files
}

// A single swap commits every member together. If one fails, the next
// build sees either the whole previous batch or an incomplete cache miss.
func (batch *sdkBatch) run(ctx context.Context, dir string, refresh bool) error {
	names := make([]string, 0, len(batch.members))
	for index, plan := range batch.members {
		names = append(names, plan.name)
		refresh = refresh || len(sdkCachedFiles(sdkMemberDir(dir, index))) == 0
	}

	label := strings.Join(names, "+")
	if !refresh {
		sourceLinef(label, "using cached build (%s)", batch.build)
		return nil
	}

	sourceLinef(label, "building %s (%s)", strings.Join(batch.pkgs, " "), batch.build)

	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, dirPerm); err != nil {
		return fmt.Errorf("create SDK cache: %w", err)
	}

	work, err := os.MkdirTemp(parent, sdkStagePrefix)
	if err != nil {
		return fmt.Errorf("stage SDK cache: %w", err)
	}
	defer removeQuietly(work)

	stage := filepath.Join(work, "batch")

	output := filepath.Join(work, "output")
	if err := os.Mkdir(output, dirPerm); err != nil {
		return fmt.Errorf("create SDK workdir: %w", err)
	}

	if err := batch.compile(ctx, output, batch.feeds, batch.pkgs); err != nil {
		return err
	}

	for index, plan := range batch.members {
		if err := plan.storeBuild(output, sdkMemberDir(stage, index), batch.build.release, batch.pkgs); err != nil {
			return fmt.Errorf("harvest %s: %w", plan.name, err)
		}
	}

	return swapTree(stage, dir)
}

func (p *sdkPlan) storeBuild(tmpDir, dir, release string, requested []string) error {
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return fmt.Errorf("create SDK output: %w", err)
	}

	kept, err := p.harvest(tmpDir, dir, branchFormat(releaseBranch(release)), requested)
	if err != nil {
		return err
	}

	if len(kept) == 0 {
		return fmt.Errorf("%w: no output for %v, check include and exclude globs", errSDKSource, p.pkgs)
	}
	// A package can produce subpackages. Require one result for every
	// requested prefix unless explicit filters select a subset.
	if len(p.includes) == 0 && len(p.excludes) == 0 {
		for _, pkg := range p.pkgs {
			if !slices.Contains(kept, pkg) {
				return fmt.Errorf("%w: missing output for package %q", errSDKSource, pkg)
			}
		}
	}

	return writeFile(filepath.Join(dir, ".done"), []byte(fmt.Sprintln(len(kept))), filePerm)
}

// By default each output belongs to the longest requested prefix in the
// entire batch. For example, "tools-extra" cannot also satisfy "tool".
// Explicit include globs can select any output, including a dependency.
func (p *sdkPlan) owner(name string, requested []string) string {
	if !matchesInclExcl(name, p.includes, p.excludes) {
		return ""
	}

	if len(p.includes) > 0 {
		return name
	}

	var owner string

	for _, pkg := range requested {
		if len(pkg) > len(owner) && strings.HasPrefix(name, pkg) {
			owner = pkg
		}
	}

	if slices.Contains(p.pkgs, owner) {
		return owner
	}

	return ""
}

// harvest copies the selected files and returns the packages they satisfy.
func (p *sdkPlan) harvest(tmpDir, dest, wantFormat string, requested []string) ([]string, error) {
	var files []string

	err := filepath.WalkDir(tmpDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.Type().IsRegular() && (strings.HasSuffix(d.Name(), ".ipk") || strings.HasSuffix(d.Name(), ".apk")) {
			files = append(files, path)
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading SDK build output %s: %w", tmpDir, err)
	}

	var kept []string

	for _, file := range files {
		fields, format, err := readPkgFields(file)
		if err != nil {
			return nil, fmt.Errorf("unreadable SDK output %s: %w", file, err)
		}

		pkg := fieldOr(fields, "Package", "")

		owner := p.owner(pkg, requested)
		if owner == "" {
			continue
		}

		if format != wantFormat {
			return nil, fmt.Errorf("%w: expected %s, got %s for %s", errSDKSource, wantFormat, format, pkg)
		}

		destination := filepath.Join(dest, filepath.Base(file))
		if _, err := os.Stat(destination); err == nil {
			// The SDK can emit the same package in multiple subdirectories.
			continue
		}

		if err := copyFile(file, destination); err != nil {
			return nil, err
		}

		kept = append(kept, owner)
	}

	return kept, nil
}
