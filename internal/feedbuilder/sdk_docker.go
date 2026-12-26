package feedbuilder

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Run as the image's build user. Package names are positional arguments,
// and the feed lines arrive on stdin, never as part of the shell program.
// A persisted SDK can contain output from a previous build. Only collect
// packages from this invocation.
const sdkScript = `
set -euo pipefail
cd /builder
shopt -s dotglob nullglob
rm -rf -- bin/*
{ cat feeds.conf.default; echo; cat; } > feeds.conf
# A pinned feed can have a detached HEAD, making git pull fail even when
# the correct checkout is present. Compilation checks the requested packages.
./scripts/feeds update -a || echo "warning: some SDK feeds failed to update" >&2
./scripts/feeds install "$@" || true
if ! grep -q '^CONFIG_CCACHE=y' .config; then
    echo 'CONFIG_CCACHE=y' >> .config
fi
make defconfig
targets=()
for pkg in "$@"; do targets+=("package/$pkg/compile"); done
make -j"$(nproc)" "${targets[@]}"
`

// A custom image is always local. Resolve the ID before picking the persistent
// SDK volume so a rebuilt tag never inherits another SDK's kernel or toolchain.
func (g sdkGroup) imageID(ctx context.Context) (string, error) {
	image := g.image
	if image == "" {
		image = fmt.Sprintf("quay.io/openwrt/sdk:%s-%s-v%s", g.build.target, g.build.subtarget, g.build.release)
		pull := command(ctx, "docker", "pull", image)

		pull.Stdout, pull.Stderr = os.Stdout, os.Stderr
		if err := pull.Run(); err != nil {
			return "", fmt.Errorf("pull SDK %s: %w", image, err)
		}
	}

	inspect := command(ctx, "docker", "image", "inspect", "--format={{.Id}}", image)
	inspect.Stderr = os.Stderr

	output, err := inspect.Output()
	if err != nil {
		return "", fmt.Errorf("inspect SDK %s: %w", image, err)
	}

	id := strings.TrimSpace(string(output))
	if !strings.HasPrefix(id, "sha256:") {
		return "", fmt.Errorf("%w: unexpected Docker image ID %q", errSDKSource, id)
	}

	return id, nil
}

func (g sdkGroup) mounts(pkgs []string) ([]string, error) {
	if g.localPackages == "" {
		return nil, nil
	}

	info, err := os.Stat(g.localPackages)
	if err != nil {
		return nil, fmt.Errorf("check local_packages: %w", err)
	}

	if !info.IsDir() || strings.Contains(g.localPackages, ":") {
		return nil, fmt.Errorf("%w: local_packages must be a directory without ':'", errSDKSource)
	}

	var mounts []string

	for _, pkg := range pkgs {
		path := filepath.Join(g.localPackages, pkg)

		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("check local package: %w", err)
		}

		if !info.IsDir() {
			return nil, fmt.Errorf("%w: local package %q must be a directory", errSDKSource, path)
		}

		mounts = append(mounts, "-v", path+":/builder/package/"+pkg+":ro")
	}

	return mounts, nil
}

func (g sdkGroup) compile(ctx context.Context, tmpDir string, feeds, pkgs []string) error {
	mounts, err := g.mounts(pkgs)
	if err != nil {
		return err
	}

	image, err := g.imageID(ctx)
	if err != nil {
		return err
	}

	key := fmt.Sprintf("%q", [][]string{{image, g.build.String()}, feeds, mounts})
	// Match the container name to the volume. Docker rejects a second
	// writer until the first has copied its packages and removed the container.
	name := fmt.Sprintf("openwrt-feed-sdk-%x", sha256.Sum256([]byte(key)))
	cidfile := filepath.Join(tmpDir, "cid")
	args := slices.Concat(
		[]string{"run", "--pull=never", "--cidfile", cidfile, "--name", name, "-i", "-v", name + ":/builder"}, mounts,
		[]string{"--entrypoint", "/bin/bash", image, "-c", sdkScript, "sdk"}, pkgs,
	)

	cmd := command(ctx, "docker", args...)
	cmd.Stdin = strings.NewReader(strings.Join(feeds, "\n") + "\n")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	runErr := cmd.Run()

	// A failed or cancelled run can also have created a container.
	cid, err := os.ReadFile(cidfile)

	id := strings.TrimSpace(string(cid))
	if id == "" || err != nil {
		// The name may belong to another build. Without our own ID,
		// leave it alone and show how to check for a stale container.
		if runErr != nil {
			return fmt.Errorf("compile SDK packages: %w (no container ID, run docker container inspect %s)", runErr, name)
		}

		if err != nil {
			return fmt.Errorf("read SDK container ID: %w", err)
		}

		return fmt.Errorf("%w: empty container ID for %s", errSDKSource, name)
	}
	defer removeSDKContainer(ctx, id)

	if runErr != nil {
		return fmt.Errorf("compile SDK packages: %w", runErr)
	}

	// Docker copies files as the invoking user. Avoid a world-writable
	// output mount and a separate root container to fix up ownership.
	cp := command(ctx, "docker", "cp", id+":/builder/bin/.", tmpDir)

	cp.Stderr = os.Stderr
	if err := cp.Run(); err != nil {
		return fmt.Errorf("copy SDK output: %w", err)
	}

	return nil
}

func removeSDKContainer(ctx context.Context, id string) {
	const cleanupTimeout = 15 * time.Second

	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	// Remove anonymous volumes only. The named SDK volume keeps ccache.
	if err := command(cleanup, "docker", "rm", "-f", "-v", id).Run(); err != nil {
		warnf("remove SDK container %s: %v", id, err)
	}
}
