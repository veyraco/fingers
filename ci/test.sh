#!/usr/bin/env bash
# TEMPORARY, to be reverted: finds the package and the test that exhaust the runner.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env
export GOTRACEBACK=all

# A test binary that grows past 6 GB is stopped with the stacks of its tasks, before the runner stops answering.
(
  while sleep 1; do
    for pid in $(ps -eo pid=,rss=,comm= | awk '$2 > 6000000 && $3 ~ /\.test$/ {print $1}'); do
      echo "WATCHDOG: stopping $pid"
      ps -o pid=,rss=,comm= -p "$pid"
      kill -QUIT "$pid"
      sleep 20
    done
  done
) &
watch=$!

log="$(mktemp)"
bad=0

# one <arguments of go test...> <package>
one() {
  local start=$SECONDS
  echo "=== $* begins"
  if go test -count=1 -v "$@" >"$log" 2>&1; then
    echo "=== $* passed in $((SECONDS - start)) s"
  else
    bad=1
    echo "=== $* FAILED in $((SECONDS - start)) s"
    grep -E '^ *--- FAIL|^panic|^fatal|^SIGQUIT|test timed out' "$log" | head -40 || true
    grep -E -A12 '_test\.go:[0-9]+:' "$log" | head -60 || true
    echo "--- the last tests that began"
    grep -E '^=== (RUN|CONT)' "$log" | tail -8 || true
    echo "--- the tasks that ran"
    grep -E -A30 '^goroutine .*\[(running|runnable)' "$log" | head -150 || true
  fi
}

for p in $(go list ./engine/... ./sim/checkers/...); do one -timeout 120s "$p"; done
for p in $(go list ./engine/... ./sim/checkers/...); do CGO_ENABLED=1 one -race -timeout 200s "$p"; done
for p in $(go list ./sim/scenarios/...); do one -timeout 330s "$p"; done

kill "$watch" || true
[ "$bad" -eq 0 ] && echo "test: ok" || { echo "test: FAILED"; exit 1; }
