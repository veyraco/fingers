#!/usr/bin/env bash
# The test jobs: fast unit tests, property tests and in-process simulation. No database, no
# container, no network, no benchmark.
#
#   ci/test.sh go            go test on every module
#   ci/test.sh race <part>   go test -race on one part of the packages whose safety rests on ordering
#   ci/test.sh               both, with every part one after the other
#
# The parts stand in ci/repocheck/parts.go, and CI runs them side by side (.github/workflows/ci.yml).

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env

what="${1:-all}"
case "$what:$#" in
  all:0 | go:1) ;;
  race:2) ;;
  *)
    problem "usage: ci/test.sh [go | race <part>]"
    exit 2
    ;;
esac

failed=()
passed=0

# A test that hangs is stopped by go test, which names it; a job that runs into its own limit leaves no log. One
# package gets this long, so that a pass ends within the limit of its job.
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

# race_part <name> runs one part of the race pass. The table at its end holds the largest memory and the time of
# each package (ci/measure): by these numbers the parts are cut.
race_part() {
  local part="$1" packages measured
  if ! packages="$(go run ./ci/repocheck part "$part")"; then
    problem "no part of the race pass named $part"
    failed+=("race $part")
    return
  fi
  measured="$(mktemp)"
  GOBIN="$TOOLS_BIN" GOFLAGS='' go build -o "$TOOLS_BIN/measure" ./ci/measure
  # At most two packages at once: two of the large ones still fit the memory of the machine.
  # shellcheck disable=SC2086  # one package a line, and no name holds a space
  CGO_ENABLED=1 run_tests "go test -race ($part)" . -race -p 2 -exec "$TOOLS_BIN/measure $measured $ROOT" $packages
  group "race pass, part $part: largest memory (MiB) and time (s) of each package"
  sort -k1,1 -rn "$measured"
  awk '/^MemTotal:/ { print "memory of the machine (MiB):", int($2 / 1024) }' /proc/meminfo 2>/dev/null || true
  endgroup
  rm -f "$measured"
}

if [ "$what" = all ] || [ "$what" = go ]; then
  while IFS= read -r m; do
    run_tests "go test in $m" "$m" ./...
  done < <(modules)
fi

limit=330s
if [ "$what" = race ]; then
  race_part "$2"
elif [ "$what" = all ]; then
  # The names come from ci/repocheck/parts.go, so that a part added there is run here too.
  if parts="$(go run ./ci/repocheck part)"; then
    for part in $parts; do
      race_part "$part"
    done
  else
    problem "the names of the parts of the race pass cannot be read"
    failed+=("race")
  fi
fi

if [ "${#failed[@]}" -ne 0 ]; then
  echo "test: FAILED (${failed[*]})"
  exit 1
fi
echo "test: ok, $passed packages with tests passed, 0 failed"
