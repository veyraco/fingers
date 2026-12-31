#!/usr/bin/env bash
# The test job: fast unit tests, property tests and in-process simulation. No database, no
# container, no network, no benchmark.
#
#   1. go test on every module
#   2. go test -race on the packages whose safety rests on ordering

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env

# TEMPORARY, taken back by the next commit: name the test that does not end.
for t in "3m ./engine/sandbox" "3m ./engine" "4m -race ./engine/sandbox" "5m -race ./engine"; do
  echo "=== DIAG $t"
  out="$(mktemp)"
  # shellcheck disable=SC2086
  CGO_ENABLED=1 timeout -s KILL 360 go test -count=1 -v -timeout $t >"$out" 2>&1 || echo "=== DIAG failed $t (exit $?)"
  grep -E '^ *--- FAIL|^ok|^FAIL|_test\.go:[0-9]+' "$out" | head -n 80
  grep -E '^=== (RUN|CONT)' "$out" | tail -n 3
  grep -A150 -m1 -E '^panic:|^fatal error:' "$out" | head -n 150
  grep -B3 -A14 -E '^goroutine [0-9]+ .*(running|runnable|semacquire|sync\.Mutex)' "$out" | head -n 200
done
exit 1

failed=()
passed=0

# run_tests <name> <directory> <arguments of go test...>
run_tests() {
  local name="$1" dir="$2" log ok
  shift 2
  log="$(mktemp)"
  group "$name"
  if (cd "$dir" && go test -count=1 "$@") 2>&1 | tee "$log"; then
    ok="$(grep -c '^ok' "$log" || true)"
    passed=$((passed + ok))
  else
    problem "$name failed"
    failed+=("$name")
  fi
  endgroup
  rm -f "$log"
}

while IFS= read -r m; do
  run_tests "go test in $m" "$m" ./...
done < <(modules)

race=()
for dir in core journal runstate shard toolcall engine sim fake local conformance/kits rpc server cmd/fingers; do
  if [ -d "$dir" ]; then race+=("./$dir/..."); fi
done
CGO_ENABLED=1 run_tests "go test -race" . -race "${race[@]}"

if [ "${#failed[@]}" -ne 0 ]; then
  echo "test: FAILED (${failed[*]})"
  exit 1
fi
echo "test: ok, $passed packages with tests passed, 0 failed"
