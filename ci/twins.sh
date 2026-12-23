#!/usr/bin/env bash
# Checks and builds the Rust twins of benchmarks, and proves that each does the same work as its Go program. A twin is a
# folder bench/<name>/rs with a Cargo.toml of its own; it is no part of the workspace under tools/. The build job runs
# this after it has built the Go programs into bin/linux-amd64/.
#
# A twin has nothing to do when neither its benchmark nor this script changed since CI_BASE. A later change of the engine
# can therefore part the two. No wrong number comes of that: a benchmark with a twin compares the two before it measures
# (ci/bench.sh), and refuses.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
# shellcheck source=ci/rust.sh
. "$ROOT/ci/rust.sh"

out="$ROOT/bin/linux-amd64"

build_twin() {
  cargo build --locked --release && cp "target/release/$1-twin" "$out/"
}

for manifest in bench/*/rs/Cargo.toml; do
  if [ ! -f "$manifest" ]; then continue; fi
  folder="$(dirname "$manifest")"
  name="$(basename "$(dirname "$folder")")"
  if unchanged "bench/$name" ci/twins.sh ci/rust.sh ci/lib.sh ci/build.sh; then
    echo "twin of $name: nothing changed"
    continue
  fi
  # rustup reads rust-toolchain.toml from here.
  cd "$folder"
  step "twin of $name: toolchain" rustup toolchain install --no-self-update
  step "twin of $name: lock file" lock_file
  step "twin of $name: formatting" cargo fmt --check
  step "twin of $name: clippy" cargo clippy --locked --all-targets -- -D warnings
  step "twin of $name: licences, advisories and sources" dependencies
  step "twin of $name: release build" build_twin "$name"
  cd "$ROOT"
  step "twin of $name: the same work as in Go" "$out/$name" -check -twin "$out/$name-twin"
done

rust_result twins
