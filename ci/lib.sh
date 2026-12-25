#!/usr/bin/env bash
# Shared helpers of the CI scripts. Sourced by the other scripts, never run.
#
# The scripts find modules, commands and benchmarks by walking the tree, so a job that adds
# a package or a module does not edit ci/.

# shellcheck disable=SC2034  # the versions below are read by the scripts that source this file

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# Tools that ci/ builds from source, each at exactly this version and in its own module graph,
# so that no tool becomes a requirement of a module here. The two Protobuf plugins also fix the
# versions of the runtime modules in go.mod: ci/generate.sh keeps them equal.
BUF_VERSION=v1.76.0
STATICCHECK_VERSION=v0.8.2
PROTOC_GEN_GO_VERSION=v1.36.12
PROTOC_GEN_CONNECT_GO_VERSION=v1.21.1

TOOLS_BIN="${TOOLS_BIN:-$ROOT/.tools/bin}"

# group and endgroup fold a part of the log on GitHub and are plain lines elsewhere.
group() {
  if [ -n "${GITHUB_ACTIONS:-}" ]; then echo "::group::$*"; else echo "== $*"; fi
}
endgroup() {
  if [ -n "${GITHUB_ACTIONS:-}" ]; then echo "::endgroup::"; fi
}

# problem prints one error line that GitHub shows on the run page.
problem() {
  if [ -n "${GITHUB_ACTIONS:-}" ]; then echo "::error::$*"; else echo "ERROR: $*" >&2; fi
}

# go_env sets the environment every use of Go needs. Any Go from 1.21 on will do: it fetches
# the toolchain that go.mod names, and builds the tools with it too, because an older
# staticcheck cannot read newer code.
go_env() {
  # Each module is built on its own go.mod, with the tag of dialect that it requires. A plain go command in a
  # checkout uses go.work instead, and so the folder dialect/ (CONTRIBUTING.md, Versions).
  export GOWORK=off
  export GOFLAGS=-mod=readonly
  # The root module requires a tag of dialect. It is read from this repository and never through the public
  # proxy, which keeps for ever what it was asked for once.
  export GOPRIVATE='github.com/veyraco/*'
  GOTOOLCHAIN="go$(awk '$1 == "go" { print $2; exit }' go.mod)"
  export GOTOOLCHAIN
}

# modules prints the directory of every Go module, the root module first.
modules() {
  find . \( -name .tools -o -name testdata -o -name node_modules -o -name target \) -prune \
    -o -name go.mod -print | sed 's|/go\.mod$||' | sort
}

# tool <binary> <package>@<version> installs a pinned tool into $TOOLS_BIN, unless this very
# version is there already.
tool() {
  local bin="$1" pkg="$2" stamp="$TOOLS_BIN/$1.version"
  if [ -x "$TOOLS_BIN/$bin" ] && [ "$(cat "$stamp" 2>/dev/null)" = "$pkg $GOTOOLCHAIN" ]; then
    return 0
  fi
  echo "installing $pkg"
  mkdir -p "$TOOLS_BIN"
  GOBIN="$TOOLS_BIN" GOFLAGS='' CGO_ENABLED=0 go install "$pkg" || return 1
  echo "$pkg $GOTOOLCHAIN" >"$stamp"
}
