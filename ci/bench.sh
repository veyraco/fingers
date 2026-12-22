#!/usr/bin/env bash
# Runs one benchmark program, bench/<name>, and keeps what it prints as .ci-out/bench.json.
# The workflow "bench" starts it by hand; no other job does.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env

name="${1:-}"
if ! [[ "$name" =~ ^[a-z][a-z0-9-]*$ ]] || [ ! -f "bench/$name/main.go" ]; then
  problem "there is no benchmark bench/<name>/main.go with the given name"
  exit 2
fi
mkdir -p .ci-out bin
CGO_ENABLED=0 go build -trimpath -o bin/bench "./bench/$name"
bin/bench | tee .ci-out/bench.json
