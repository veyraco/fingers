#!/usr/bin/env bash
# Shared helpers of the scripts that check Rust code: ci/tools.sh and ci/twins.sh. Sourced after ci/lib.sh, never run.
#
# Every check is a step. All steps run even after a failure, so one run shows everything that is wrong; the script ends
# with rust_result.

deny_version=0.22.3
deny_sha256=f035cdae94653ba549241b4ef9e442b35649e9f7f5c1ee462381571763a9ff8c

export CARGO_INCREMENTAL=0 CARGO_TERM_COLOR=always

failed=()

# step <name> <command...> runs one check in its own part of the log.
step() {
  local name="$1"
  shift
  group "$name"
  if ! "$@"; then
    problem "$name failed"
    failed+=("$name")
  fi
  endgroup
}

# The lock file is not made on a developer's machine by rule, so a stale one is printed as it should be.
lock_file() {
  if cargo metadata --locked --format-version 1 >/dev/null; then return 0; fi
  cargo metadata --format-version 1 >/dev/null || return 1
  echo "Cargo.lock is missing or stale. This is the right content:"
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

# unchanged <path...> succeeds when none of the paths changed since CI_BASE, the commit the change is compared with.
# Without a usable CI_BASE it fails, and everything runs.
unchanged() {
  local base
  [ -n "${CI_BASE:-}" ] && base="$(git merge-base "$CI_BASE" HEAD 2>/dev/null)" &&
    git diff --quiet "$base" HEAD -- "$@"
}

# rust_result <name> prints the last line of a script and gives its exit status.
rust_result() {
  if [ "${#failed[@]}" -ne 0 ]; then
    echo "$1: FAILED (${failed[*]})"
    return 1
  fi
  echo "$1: ok"
}
