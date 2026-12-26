#!/usr/bin/env bash
# Exercise the checkers with controlled Git and coverage output.
set -euo pipefail

make_cmd=${1:-make}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/target repo/.git"
EXPECTED_ROOT=$(cd "$tmp/target repo" && pwd -P)
export EXPECTED_ROOT
unset FAIL TEXT GO_STATUS
cat > "$tmp/git" <<'GIT'
#!/usr/bin/env sh
set -eu
[ "$(pwd -P)" = "$EXPECTED_ROOT" ]
[ "$GIT_DIR" = .git ] && [ "$GIT_WORK_TREE" = . ] || exit 2
[ -z "${GIT_INDEX_FILE:-}" ]
case "$1" in
    ls-files) printf 'source file.go\n' ;;
    check-attr)
        [ "$#" -eq 3 ] && [ "$2" = --stdin ] && [ "$3" = text ] || exit 2
        [ "$(cat)" = 'source file.go' ]
        printf 'source file.go: text: %s\n' "${TEXT:-unset}" ;;
    *) exit 2 ;;
esac
# A command can fail after writing partial output.
if [ "$1" = "${FAIL:-}" ]; then exit 128; fi
GIT

cat > "$tmp/go" <<'GO'
#!/usr/bin/env sh
set -eu
[ "$1" = tool ] && [ "$2" = cover ] && [ "$3" = -func=profile ] || exit 2
printf '%s\n' "$REPORT"
exit "${GO_STATUS:-0}"
GO
chmod +x "$tmp/git" "$tmp/go"
export PATH="$tmp:$PATH"

expect_failure() {
    if "$@" > "$tmp/output" 2>&1; then
        echo "Expected failure: $*" >&2
        cat "$tmp/output" >&2
        exit 1
    fi
}

attrs=(scripts/gitattributes-check.sh --git-dir "$tmp/target repo" --disable-color)
GIT_INDEX_FILE="$tmp/caller-index" "${attrs[@]}"
scripts/gitattributes-check.sh --git-dir "$tmp/target repo/.git" --disable-color
rmdir "$tmp/target repo/.git"
printf 'gitdir: ../metadata\n' > "$tmp/target repo/.git"
"${attrs[@]}"
FAIL=ls-files expect_failure "${attrs[@]}"
FAIL=check-attr expect_failure "${attrs[@]}"
for text in auto unspecified; do
    TEXT="$text" expect_failure "${attrs[@]}"
    grep -Fq "source file.go: text: $text" "$tmp/output"
done

coverage=(scripts/check-coverage.sh profile 90)
REPORT='total: (statements) 90.0%' "${coverage[@]}"
REPORT='total: (statements) 100%' "${coverage[@]}"
REPORT='total: (statements) 89.9%' expect_failure "${coverage[@]}"
REPORT='pkg/file.go:1: main 100%' expect_failure "${coverage[@]}"
REPORT='total: (statements) 100% junk' expect_failure "${coverage[@]}"
REPORT='total: broken 100%' expect_failure "${coverage[@]}"
REPORT='total: (statements) n/a' expect_failure "${coverage[@]}"
REPORT='total: (statements) 100' expect_failure "${coverage[@]}"
REPORT='total: (statements) 101%' expect_failure "${coverage[@]}"
REPORT=$'total: (statements) 95%\ntotal: (statements) 90%' expect_failure "${coverage[@]}"
REPORT='total: (statements) 95%' expect_failure scripts/check-coverage.sh profile invalid
REPORT='total: (statements) 95%' expect_failure scripts/check-coverage.sh profile '90 101'
REPORT='total: (statements) 95%' expect_failure scripts/check-coverage.sh profile 90 101
REPORT='total: (statements) 95%' GO_STATUS=2 expect_failure "${coverage[@]}"

# A shared test prerequisite used to suppress the second suite. Inspect the
# recipes in isolation, without running Go, Docker or local configuration.
cp Makefile go.mod "$tmp/"
dry_run() {
    env -i PATH="$PATH" HOME="$tmp" "$make_cmd" -C "$tmp" -n --no-print-directory \
        -o test.checks -o test.config GO_TEST_CMD=run-suite COMMON_ARCH=amd64 \
        GO_TEST_REPEAT_COUNT=3 GO_TEST_SHUFFLE=off GO_TEST_TAGS=extra "$@"
}
for first in test.repeat test.coverage; do
    second=test.repeat
    if [[ $first == test.repeat ]]; then second=test.coverage; fi
    dry_run "$first" "$second" ARGS=-coverpkg=./subset/... > "$tmp/recipes"
    grep -Eq '^run-suite .* -count=3 -shuffle=off -tags=extra ' "$tmp/recipes"
    grep -Eq '^run-suite .* -tags=coverage,extra -coverpkg=' "$tmp/recipes"
    grep -Eq -- '-coverprofile=[^ ]+ -coverpkg=\./subset/\.\.\. ' "$tmp/recipes"
done
dry_run test.docker.repeat test.docker.coverage > "$tmp/recipes"
for option in ARGS GO_TEST_TAGS GO_TEST_REPEAT_COUNT GO_TEST_SHUFFLE GO_TEST_COVERAGE_THRESHOLD GO_TEST_COVERAGE_EXCLUDE; do
    [[ $(grep -c -- "-e $option " "$tmp/recipes") == 2 ]]
done

# A successful runner that writes no profile must not reuse stale coverage.
mkdir -p "$tmp/artifacts"
printf 'stale\n' > "$tmp/artifacts/coverage.out.tmp"
printf 'saved\n' > "$tmp/artifacts/coverage.out"
expect_failure env -i PATH="$PATH" HOME="$tmp" "$make_cmd" -s -C "$tmp" \
    -o test.checks -o test.config test.coverage GO_TEST_CMD=true
grep -Fq 'Missing coverage profile' "$tmp/output"
[[ ! -e "$tmp/artifacts/coverage.out.tmp" ]]
grep -Fxq saved "$tmp/artifacts/coverage.out"
