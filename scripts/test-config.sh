#!/usr/bin/env bash
# Test configuration and deployment with isolated checkouts and a local receiver.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp Makefile "$tmp/"
cd "$tmp"
src="$tmp/sync/openwrt/feed-builder"
mkdir -p "$src" "$tmp/xdg"
ln -s "$src" "$tmp/xdg/openwrt-feed-builder"
printf 'DEPLOY_DEST := build:/src\nPUBLISH_DEST := web:/feeds\n' > "$src/config.mk"
printf 'output_dir: releases\n' > "$src/config.yaml"

run_clean() {
    env -i PATH="$PATH" HOME="$tmp" TMPDIR="$tmp" "$@"
}

run_clean XDG_CONFIG_HOME="$tmp/xdg" "${1:-make}" -f Makefile -f - check <<'MAKE'
check: config.yaml
	test "$(TMPDIR)" = "$(HOME)"
	test "$(DEPLOY_DEST)" = build:/src
	test "$(PUBLISH_DEST)" = web:/feeds
MAKE
cmp "$src/config.yaml" config.yaml

# No scripts exist in this isolated checkout. A dry run must only print them.
run_clean "${1:-make}" -n test.coverage >/dev/null

# XDG test settings must reach Docker even when they were never in the shell.
cat >> "$src/config.mk" <<'MAKE'
ARGS := -run TestFromConfig
GO_TEST_TAGS += cfgtag
GO_TEST_REPEAT_COUNT := 4
GO_TEST_SHUFFLE := off
GO_TEST_COVERAGE_THRESHOLD := 72
GO_TEST_COVERAGE_EXCLUDE := skipme
MAKE
printf 'ARGS += -v\nGO_TEST_TAGS += localtag\n' > local.mk
cat > docker <<'DOCKER'
#!/usr/bin/env sh
set -eu
[ "$ARGS" = '-run TestFromConfig -v' ]
[ "$GO_TEST_TAGS" = "cfgtag localtag" ]
[ "$GO_TEST_REPEAT_COUNT" = 4 ]
[ "$GO_TEST_SHUFFLE" = off ]
[ "$GO_TEST_COVERAGE_THRESHOLD" = 72 ]
[ "$GO_TEST_COVERAGE_EXCLUDE" = skipme ]
case " $* " in
    *" $EXPECTED_IMAGE sh -c "*) ;;
    *) exit 1 ;;
esac
# The inner make sees local.mk again. Check its command without executing it.
for var in ARGS GO_TEST_TAGS GO_TEST_REPEAT_COUNT GO_TEST_SHUFFLE GO_TEST_COVERAGE_THRESHOLD GO_TEST_COVERAGE_EXCLUDE; do
    case "$*" in
        *"$var=\"\$$var\""*) ;;
        *) exit 1 ;;
    esac
done
touch docker-called
DOCKER
chmod +x docker
for target in test.docker.coverage test.docker.alpine.coverage; do
    image=stub
    if [[ $target == test.docker.alpine.* ]]; then image=stub-alpine; fi
    run_clean PATH="$tmp:$PATH" XDG_CONFIG_HOME="$tmp/xdg" EXPECTED_IMAGE="$image" \
        "${1:-make}" -s "$target" GO_DOCKER_IMAGE=stub GO_DOCKER_ALPINE_IMAGE=stub-alpine
    test -f docker-called
    rm docker-called
done
rm local.mk

# An empty XDG_CONFIG_HOME resolves to the same files as an unset variable.
ln -s "$tmp/xdg" "$tmp/.config"
run_clean XDG_CONFIG_HOME= "${1:-make}" -f Makefile -f - check <<'MAKE'
check:
	test "$(PUBLISH_DEST)" = web:/feeds
	test "$(FEED_CONFIG_SRC)" = "$(HOME)/.config/openwrt-feed-builder/config.yaml"
MAKE
rm "$tmp/.config"

# The source is optional. Local overrides must also work in a standalone checkout.
printf 'DEPLOY_DEST := local:/src\n' > local.mk
run_clean XDG_FEED_BUILDER="$src" "${1:-make}" -f Makefile -f - check <<'MAKE'
check:
	test "$(DEPLOY_DEST)" = local:/src
	test "$(PUBLISH_DEST)" = web:/feeds
MAKE
run_clean "${1:-make}" -f Makefile -f - check <<'MAKE'
check:
	test "$(DEPLOY_DEST)" = local:/src
	test -s config.yaml
MAKE
rm local.mk

if run_clean "${1:-make}" XDG_FEED_BUILDER= help > output 2>&1; then
    echo "Expected an empty XDG_FEED_BUILDER to fail" >&2
    exit 1
fi
grep -Fq 'XDG_FEED_BUILDER must not be empty' output

# A stale checkout must not silently win when Make splits the XDG path.
if run_clean XDG_CONFIG_HOME="$tmp/config with spaces" \
    "${1:-make}" help > output 2>&1; then
    echo "Expected a whitespace error for XDG_CONFIG_HOME" >&2
    exit 1
fi
grep -Fq 'XDG_FEED_BUILDER must not contain whitespace' output
if run_clean HOME="$tmp/home with spaces" "${1:-make}" help > output 2>&1; then
    echo "Expected a whitespace error for HOME" >&2
    exit 1
fi
grep -Fq 'XDG_FEED_BUILDER must not contain whitespace' output

# Publish must verify the exact source sent to rsync, even when it differs
# from output_dir. The two tools only record their calls in this checkout.
mkdir "custom tree"
cat > builder <<'EOF'
#!/usr/bin/env sh
set -eu
[ "$#" -eq 4 ] && [ "$1" = -c ] && [ "$2" = config.yaml ] && [ "$3" = verify ] || exit 2
printf 'verify %s\n' "$4" >> trace
exit "$VERIFY_STATUS"
EOF
cat > rsync <<'EOF'
#!/usr/bin/env sh
set -eu
while [ "${1#-}" != "$1" ]; do shift; done
[ "$#" -eq 2 ] && [ "$2" = web:/feeds ] || exit 2
printf 'rsync %s\n' "$1" >> trace
EOF
chmod +x builder rsync

publish() {
    run_clean PATH="$tmp:$PATH" XDG_CONFIG_HOME="$tmp/xdg" VERIFY_STATUS="$1" \
        "$2" publish FEEDBUILDER=./builder PUBLISH_SRC='custom tree' PUBLISH_PROGRESS=
}

publish 0 "${1:-make}"
printf 'verify custom tree\nrsync custom tree\n' | cmp - trace
: > trace
if publish 1 "${1:-make}" > output 2>&1; then
    echo "Expected publish to abort on verification failure" >&2
    exit 1
fi
printf 'verify custom tree\n' | cmp - trace

# Test the receiver-side protection with real rsync between local directories.
# Minimal Go test images may lack rsync.
if ! command -v rsync >/dev/null; then
    echo "Skipping local deploy test (rsync unavailable)"
    exit 0
fi

mkdir sender receiver
cp Makefile sender/
printf '# receiver settings\n' > receiver/local.mk
printf 'output_dir: host\n' > receiver/config.yaml
touch receiver/stale receiver/.releases.feedbuilder.lock

deploy_local() {
    run_clean "${1:-make}" -C sender deploy "DEPLOY_DEST=$tmp/receiver"
}

deploy_local "${1:-make}"
grep -Fxq '# receiver settings' receiver/local.mk
grep -Fxq 'output_dir: host' receiver/config.yaml
test ! -e receiver/stale
test -f receiver/.releases.feedbuilder.lock

# Same size and timestamps, different contents. A metadata-only sync misses both.
printf '# deployed settings\n' > sender/local.mk
printf 'output_dir: feed\n' > sender/config.yaml
touch -r receiver/local.mk sender/local.mk
touch -r receiver/config.yaml sender/config.yaml
deploy_local "${1:-make}"
cmp sender/local.mk receiver/local.mk
cmp sender/config.yaml receiver/config.yaml
