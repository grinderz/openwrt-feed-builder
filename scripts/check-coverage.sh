#!/usr/bin/env bash
set -o errtrace -o pipefail -o noclobber -o errexit -o nounset

APP="check-coverage"

exit_error() {
  echo "${APP} error: ${1}" >&2
  exit "${2:-1}"
}

PROFILE=${1:-}
[ -z "${PROFILE}" ] && exit_error "path to profile file is required"

THRESHOLD=${2:-}
[ -z "${THRESHOLD}" ] && exit_error "coverage threshold is not set"

[ "$#" -eq 2 ] || exit_error "expected a profile and a single coverage threshold"

export LC_ALL=C
[[ $THRESHOLD =~ ^[0-9]+([.][0-9]+)?$ ]] || exit_error "invalid coverage threshold: $THRESHOLD"

# Require one percentage before comparing numerically. A missing total or
# nonnumeric field could otherwise pass an awk string comparison.
go tool cover -func="$PROFILE" | awk -v threshold="$THRESHOLD" '
  $1 == "total:" {
    count++
    if (NF == 3 && $2 == "(statements)") coverage = $3
  }
  END {
    if (count != 1 || coverage !~ /^[0-9]+([.][0-9]+)?%$/ || coverage + 0 > 100) {
      print "Missing or invalid coverage total"
      exit 1
    }
    if (coverage + 0 < threshold + 0) {
      print "coverage: " coverage ", expected threshold: " threshold "%"
      exit 1
    }
  }'
