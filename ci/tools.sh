#!/usr/bin/env bash
# The tools job: checks, tests and builds the Rust workspace under tools/.
#
# It has nothing to do, and succeeds at once, when the workspace does not exist or when no file it depends on
# changed since CI_BASE, the commit the change is compared with. Without a usable CI_BASE it runs everything.
#
# Every step runs even after a failure, so one run shows everything that is wrong.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"

# What the job depends on: the workspace, the files its tests and texts are read from, and the job itself.
inputs=(tools conformance/tools conformance/texts ci/tools.sh ci/lib.sh)

deny_version=0.22.3
deny_sha256=f035cdae94653ba549241b4ef9e442b35649e9f7f5c1ee462381571763a9ff8c

if [ ! -f tools/Cargo.toml ]; then
  echo "tools: ok, there is no Rust workspace"
  exit 0
fi
if [ -n "${CI_BASE:-}" ] && base="$(git merge-base "$CI_BASE" HEAD 2>/dev/null)"; then
  if git diff --quiet "$base" HEAD -- "${inputs[@]}"; then
    echo "tools: ok, nothing changed since $base"
    exit 0
  fi
fi

# rustup reads tools/rust-toolchain.toml and cargo reads tools/.cargo/config.toml (four build jobs) from here.
cd tools
export CARGO_INCREMENTAL=0 CARGO_TERM_COLOR=always

status=0
failed=()

# step <name> <command...> runs one check in its own part of the log.
step() {
  local name="$1"
  shift
  group "$name"
  if ! "$@"; then
    problem "tools: $name failed"
    failed+=("$name")
    status=1
  fi
  endgroup
}

# The lock file is not made on a developer's machine by rule, so a stale one is printed as it should be.
lock_file() {
  if cargo metadata --locked --format-version 1 >/dev/null; then return 0; fi
  cargo metadata --format-version 1 >/dev/null || return 1
  echo "tools/Cargo.lock is missing or stale. This is the right content:"
  cat Cargo.lock
  return 1
}

# install_deny puts the pinned release of cargo-deny into .tools/, which git ignores.
install_deny() {
  local name="cargo-deny-$deny_version-x86_64-unknown-linux-musl" archive="$ROOT/.tools/cargo-deny.tar.gz"
  mkdir -p "$ROOT/.tools"
  curl --fail --silent --show-error --location --retry 3 --output "$archive" \
    "https://github.com/EmbarkStudios/cargo-deny/releases/download/$deny_version/$name.tar.gz" &&
    echo "$deny_sha256  $archive" | sha256sum --check --quiet &&
    tar --extract --gzip --file "$archive" --directory "$ROOT/.tools" --strip-components 1 "$name/cargo-deny"
}

dependencies() {
  install_deny && "$ROOT/.tools/cargo-deny" --locked check
}

step 'toolchain' rustup toolchain install --no-self-update
step 'lock file' lock_file
step 'formatting' cargo fmt --all --check
step 'clippy' cargo clippy --locked --workspace --all-targets -- -D warnings
step 'licences, advisories and sources' dependencies
step 'tests' cargo test --locked --workspace --no-fail-fast
step 'release build' cargo build --locked --release -p fingers-toolhost --target x86_64-unknown-linux-gnu

if [ "$status" -ne 0 ]; then
  echo "tools: FAILED (${failed[*]})"
else
  echo "tools: ok"
fi
exit "$status"
