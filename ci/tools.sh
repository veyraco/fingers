#!/usr/bin/env bash
# The tools job: checks, tests and builds the Rust workspace under tools/.
#
# It has nothing to do, and succeeds at once, when the workspace does not exist or when no file it depends on
# changed since CI_BASE, the commit the change is compared with. Without a usable CI_BASE it runs everything.
#
# Every step runs even after a failure, so one run shows everything that is wrong.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
# shellcheck source=ci/rust.sh
. "$ROOT/ci/rust.sh"

# What the job depends on: the workspace, the files its tests and texts are read from, and the job itself.
inputs=(tools conformance/tools conformance/texts ci/tools.sh ci/rust.sh ci/lib.sh)

if [ ! -f tools/Cargo.toml ]; then
  echo "tools: ok, there is no Rust workspace"
  exit 0
fi
if unchanged "${inputs[@]}"; then
  echo "tools: ok, nothing changed since $CI_BASE"
  exit 0
fi

# rustup reads tools/rust-toolchain.toml and cargo reads tools/.cargo/config.toml (four build jobs) from here.
cd tools

step 'toolchain' rustup toolchain install --no-self-update
step 'lock file' lock_file
step 'formatting' cargo fmt --all --check
step 'clippy' cargo clippy --locked --workspace --all-targets -- -D warnings
step 'licences, advisories and sources' dependencies
step 'tests' cargo test --locked --workspace --no-fail-fast
step 'release build' cargo build --locked --release -p fingers-toolhost --target x86_64-unknown-linux-gnu

rust_result tools
