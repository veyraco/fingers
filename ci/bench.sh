#!/usr/bin/env bash
# Runs one benchmark program, bench/<name>, and keeps what it prints as .ci-out/bench.json.
# The workflow "bench" starts it by hand; no other job does. What stands behind the name goes to the program.
#
# A benchmark with a Rust twin, bench/<name>/rs, gets the built twin with the flag -twin. The Go program starts it, and
# what both print goes into the one file.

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
twin=()
if [ -f "bench/$name/rs/Cargo.toml" ]; then
  (cd "bench/$name/rs" && rustup toolchain install --no-self-update && cargo build --locked --release)
  twin=(-twin "bench/$name/rs/target/release/$name-twin")
fi
bin/bench "${twin[@]}" "${@:2}" | tee .ci-out/bench.json
