#!/usr/bin/env bash
# Records one area of the conformance corpus from the frozen TypeScript code.
#
#   legacy/ts/extract/run-all.sh [--check] <area>
#
# An area is a folder beside this script that holds a run.mjs: loop, dialect or tools. The result is
# conformance-<area>.tar in the root of the repository, with every recorded file under conformance/. With --check a
# file that differs from the committed one is an error; the tar is written all the same, so the difference can be read.
#
# It runs only in the workflow "legacy-extract", which is started by hand: this is the one place where the frozen code
# is executed. The recorders use a fake model and open no connection; only npm does, for the locked packages.
set -euo pipefail
cd "$(dirname "$0")/../../.."

check=()
if [ "${1:-}" = --check ]; then
  check=(--check)
  shift
fi
area="${1:-}"
recorder="legacy/ts/extract/$area/run.mjs"
if [ "$#" -ne 1 ] || [[ ! "$area" =~ ^[a-z]+$ ]] || [ ! -f "$recorder" ]; then
  echo "usage: legacy/ts/extract/run-all.sh [--check] <area>, where legacy/ts/extract/<area>/run.mjs exists" >&2
  exit 2
fi
if [ "${GITHUB_ACTIONS:-}" != true ]; then
  echo "this script runs only in the legacy-extract workflow" >&2
  exit 2
fi

# The versions of the lock file, and no install script of any package.
(cd legacy/ts && npm ci --ignore-scripts --no-audit --no-fund)

output="$(mktemp -d)"
mkdir "$output/conformance"
status=0
node "$recorder" "${check[@]}" "$output/conformance" || status=$?
tar --create --file "conformance-$area.tar" --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 \
  --directory "$output" conformance
exit "$status"
