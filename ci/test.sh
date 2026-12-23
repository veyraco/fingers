#!/usr/bin/env bash
# PROOF ONLY, never merged: each deliberate fault is applied alone, and the tests that fail are
# listed.
# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env
for patch in proof/*.patch; do
  git apply "$patch"
  echo "PROOF $(basename "$patch" .patch)"
  go test -count=1 ./shard ./runstate/... >"${RUNNER_TEMP:-/tmp}/out" 2>&1 || true
  grep -E '^ *--- FAIL|build failed|^panic|_test.go:[0-9]+: ' "${RUNNER_TEMP:-/tmp}/out" | cut -c1-330 | head -30 | sed 's/^/PROOF   /' || echo 'PROOF   no test failed'
  git apply -R "$patch"
done
echo "test: FAILED (this commit proves the red side)"
exit 1
