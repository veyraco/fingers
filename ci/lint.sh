#!/usr/bin/env bash
# The lint job. It runs every check and reports all failures at the end, so one run shows
# everything that is wrong.
#
#   1. shellcheck on ci/
#   2. the self-test of the public-repository check
#   3. the public-repository check itself
#   4. the texts the model sees: files, index and legacy source agree

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"

status=0
fail() {
  problem "$*"
  status=1
}

group "shellcheck"
if command -v shellcheck >/dev/null 2>&1; then
  shellcheck --external-sources --severity=warning ci/*.sh || fail "shellcheck found problems in ci/"
else
  fail "shellcheck is not installed on this machine"
fi
endgroup

group "public repository: self-test"
ci/check-public.sh --self-test || fail "the self-test of ci/check-public.sh failed"
endgroup

group "public repository"
ci/check-public.sh || fail "public-repository rule broken (CONTRIBUTING.md, What must never be committed)"
endgroup

group "model-facing texts"
python3 conformance/texts/extract.py --check || fail "conformance/texts differs from its index or from the legacy source (conformance/texts/README.md)"
endgroup

if [ "$status" -ne 0 ]; then
  echo "lint: FAILED"
else
  echo "lint: ok"
fi
exit "$status"
