#!/usr/bin/env bash
# TEMPORARY, to be reverted: shows failing tests and the peak memory of the race tests of the engine.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env

# Every second the memory of the test binaries is noted; one past 12.5 GB is stopped before the runner stops answering.
peak="$(mktemp)"
(
  while sleep 1; do
    ps -eo pid=,rss=,comm= | awk '$3 ~ /\.test$/ {print $1, $2, $3}' | while read -r pid rss name; do
      echo "$rss $name" >>"$peak"
      if [ "$rss" -gt 12500000 ]; then
        echo "WATCHDOG: stopping $name at $rss kB"
        kill -QUIT "$pid"
        sleep 20
      fi
    done
  done
) &
watch=$!

log="$(mktemp)"
bad=0

# one <name> <arguments of go test...>
one() {
  local name="$1" start=$SECONDS
  shift
  : >"$peak"
  echo "=== $name begins"
  if go test -count=1 -v -timeout 270s "$@" >"$log" 2>&1; then
    echo "=== $name passed in $((SECONDS - start)) s"
  else
    bad=1
    echo "=== $name FAILED in $((SECONDS - start)) s"
    grep -E '^ *--- FAIL|^panic|^fatal|^SIGQUIT|test timed out' "$log" | head -40 || true
    grep -E -A3 '_test\.go:[0-9]+:' "$log" | cut -c1-300 | head -60 || true
    echo "--- the last tests that began"
    grep -E '^=== (RUN|CONT)' "$log" | tail -8 || true
  fi
  echo "=== $name peak memory: $(sort -rn "$peak" | head -1) (kB)"
}

one "engine" ./engine
one "engine/sandbox" ./engine/sandbox
CGO_ENABLED=1 one "race engine/sandbox" -race ./engine/sandbox
CGO_ENABLED=1 one "race engine" -race ./engine

# The same package as main has it, to compare the memory.
main="$(mktemp -d)"
git fetch -q --depth 1 origin main
git worktree add -q "$main/w" FETCH_HEAD
cd "$main/w" && CGO_ENABLED=1 one "race engine of main" -race ./engine

kill "$watch" || true
[ "$bad" -eq 0 ] && echo "test: ok" || { echo "test: FAILED"; exit 1; }
