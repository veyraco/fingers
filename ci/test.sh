#!/usr/bin/env bash
# The test job: fast unit tests, property tests and in-process simulation. No database, no
# container, no network, no benchmark.
#
#   1. go test on every module
#   2. go test -race on the packages whose safety rests on ordering

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env

failed=()
passed=0

# The race pass records the largest memory and the time of each package (ci/measure).
measured="$(mktemp)"
GOBIN="$TOOLS_BIN" GOFLAGS='' go build -o "$TOOLS_BIN/measure" ./ci/measure

# A test that hangs is stopped by go test, which names it; a job that runs into its own limit leaves no log. One
# package gets this long, so that both passes end within the limit of the job.
limit=6m

# run_tests <name> <directory> <arguments of go test...>
run_tests() {
  local name="$1" dir="$2" log ok
  shift 2
  log="$(mktemp)"
  group "$name"
  if (cd "$dir" && go test -count=1 -timeout "$limit" "$@") 2>&1 | tee "$log"; then
    ok="$(grep -c '^ok' "$log" || true)"
    passed=$((passed + ok))
  else
    problem "$name failed"
    failed+=("$name")
  fi
  endgroup
  rm -f "$log"
}

race=()
for dir in core journal runstate shard toolcall engine sim fake local conformance/kits rpc server cmd/fingers; do
  if [ -d "$dir" ]; then race+=("./$dir/..."); fi
done
limit=8m
CGO_ENABLED=1 run_tests "go test -race" . -race -p 1 -exec "$TOOLS_BIN/measure $measured $ROOT" "${race[@]}"

group "race pass: largest memory (MiB) and time (s) of each package"
sort -k1,1 -rn "$measured"
free -m
endgroup

if [ "${#failed[@]}" -ne 0 ]; then
  echo "test: FAILED (${failed[*]})"
  exit 1
fi
echo "test: ok, $passed packages with tests passed, 0 failed"
