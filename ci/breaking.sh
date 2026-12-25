#!/usr/bin/env bash
# Compares the Protobuf contracts with the newest release of the engine: a change that a deployed
# reader or a stored journal could not read is refused (buf.yaml, breaking). While the engine has
# no release there is nothing to protect, and the check says so and passes.
#
#   ci/breaking.sh              compare proto/ with the newest root tag vX.Y.Z
#   ci/breaking.sh --self-test  prove the choice of the tag, that a broken contract is refused, and that
#                               the clone it runs in stays as it is
#
# It needs buf in $TOOLS_BIN, which ci/generate.sh puts there. The tags are asked of the remote
# "origin", because CI checks out one commit without tags. A remote that does not answer is a
# failure: no answer does not mean that there is no release.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"

# newest_release reads lines of `git ls-remote --tags` and prints the newest tag vX.Y.Z of the root
# module, or nothing. Tags of other modules (dialect/v1.2.3, tools-v1.2.3) and pre-releases do not count.
newest_release() {
  { grep -oE '[[:space:]]refs/tags/v[0-9]+\.[0-9]+\.[0-9]+$' || true; } | sed 's|.*/||' | sort -V | tail -n 1
}

# breaking <old tree> [<tree>] compares the contracts of two trees; the second is this one by default.
breaking() {
  "$TOOLS_BIN/buf" breaking "${2:-.}" --against "$1"
}

# fetch_release <tag> <folder> writes the contracts of a release of the remote "origin" into the folder.
# It fetches into a repository of its own: --depth 1 would cut the history of the clone it runs in.
fetch_release() {
  mkdir "$2" &&
    git init --quiet "$work/git" &&
    git -C "$work/git" fetch --quiet --depth 1 --no-tags "$(git remote get-url origin)" "refs/tags/$1" &&
    git -C "$work/git" archive FETCH_HEAD buf.yaml proto | tar -x -C "$2"
}

expect_release() {
  local got
  got="$(printf '%b' "$2" | newest_release)"
  if [ "$got" != "$1" ]; then
    problem "self-test: the newest release is '$got', want '$1'"
    status=1
  fi
}

self_test() {
  expect_release '' ''
  expect_release '' 'a\trefs/tags/dialect/v0.4.0\nb\trefs/tags/tools-v0.2.0\nc\trefs/tags/v1.0.0-rc.1\n'
  expect_release 'v0.10.0' 'a\trefs/tags/v0.9.0\nb\trefs/tags/v0.10.0\nc\trefs/tags/v0.2.0\nd\trefs/tags/dialect/v3.0.0\n'

  local name
  for name in old same added broken; do
    mkdir -p "$work/$name/proto/sample/v1"
    cp buf.yaml "$work/$name/"
  done
  sample old '  string id = 1;'
  sample same '  string id = 1;'
  sample added '  string id = 1;\n  string note = 2;'
  sample broken '  int64 id = 1;'
  for name in same added; do
    if ! breaking "$work/old" "$work/$name"; then
      problem "self-test: the contract '$name' is refused"
      status=1
    fi
  done
  # The text of the finding is asked for, because buf also fails when it cannot read its input.
  if breaking "$work/old" "$work/broken" >"$work/log" 2>&1 || ! grep -q 'changed type' "$work/log"; then
    cat "$work/log"
    problem "self-test: a field that changed its type is accepted"
    status=1
  fi
  expect_whole_clone
}

# expect_whole_clone fetches a release in a clone with its whole history: the contracts arrive, and
# the history of the clone is not cut.
expect_whole_clone() {
  local name
  (
    # No setting of the person who runs this may change the sample, and it needs a name.
    export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
    export GIT_AUTHOR_NAME=sample GIT_AUTHOR_EMAIL=sample@example.invalid
    export GIT_COMMITTER_NAME=sample GIT_COMMITTER_EMAIL=sample@example.invalid
    git init --quiet "$work/origin"
    cp -R "$work/old/." "$work/origin/"
    git -C "$work/origin" add .
    for name in one two three; do
      git -C "$work/origin" commit --quiet --allow-empty -m "$name"
    done
    git -C "$work/origin" tag v0.1.0
    git clone --quiet "file://$work/origin" "$work/clone"
  )
  if ! (cd "$work/clone" && fetch_release v0.1.0 "$work/fetched") ||
    ! diff -r "$work/old" "$work/fetched"; then
    problem "self-test: the contracts of a release did not arrive"
    status=1
  fi
  if [ "$(git -C "$work/clone" rev-parse --is-shallow-repository)" != false ] ||
    [ "$(git -C "$work/clone" rev-list --count HEAD)" != 3 ]; then
    problem "self-test: fetching a release cut the history of the clone"
    status=1
  fi
}

# sample <tree> <fields> writes a contract with one message.
sample() {
  printf 'syntax = "proto3";\n\npackage sample.v1;\n\nmessage Sample {\n%b\n}\n' "$2" >"$work/$1/proto/sample/v1/sample.proto"
}

check() {
  local refs tag
  refs="$(git ls-remote --tags --refs origin)" || { problem "the tags of origin could not be read"; exit 1; }
  tag="$(printf '%s\n' "$refs" | newest_release)"
  if [ -z "$tag" ]; then
    echo "breaking: ok, nothing to compare with: the engine has no release (no tag vX.Y.Z) yet"
    return 0
  fi
  echo "comparing proto/ with $tag"
  fetch_release "$tag" "$work/release" || { problem "the release $tag could not be fetched"; exit 1; }
  if ! breaking "$work/release"; then
    problem "proto/ breaks a contract of the release $tag"
    status=1
    return 0
  fi
  echo "breaking: ok, no contract of $tag is broken"
}

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
status=0
case "${1:-}" in
  --self-test)
    self_test
    if [ "$status" -eq 0 ]; then echo "breaking self-test: ok"; fi
    ;;
  '') check ;;
  *)
    problem "usage: ci/breaking.sh [--self-test]"
    exit 2
    ;;
esac
exit "$status"
