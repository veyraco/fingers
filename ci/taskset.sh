#!/usr/bin/env bash
# The parts for a run of the measured set (bench/tasks), for a machine on which nothing is built:
#
#   1. fingers, fingers-toolhost and tasks for linux/amd64 and linux/arm64 in .ci-out/taskset/, with the Dockerfile of
#      the machine, the example settings and prices, the commit and SHA256SUMS
#   2. the image of bench/tasks/Dockerfile, and in a container of it "tasks check" with the built program, without
#      network: every solution of the set passes with the tools of the image
#
# No model is called and no key is read. The workflow "taskset", started by hand, keeps the folder as an artifact; the
# job "taskset" of ci.yml runs this script for a pull request and does nothing when no input of it changed since CI_BASE.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
# shellcheck source=ci/rust.sh
. "$ROOT/ci/rust.sh"

inputs=(bench/tasks ci/taskset.sh .github/workflows/taskset.yml)
if unchanged "${inputs[@]}"; then
  echo "taskset: ok, nothing changed since $CI_BASE"
  exit 0
fi

go_env
out="$ROOT/.ci-out/taskset"
platforms=(amd64 arm64)
programs=(fingers fingers-toolhost tasks)
version="$(git describe --tags --match 'v*' --always --dirty)"
rm -rf "$out"
mkdir -p "$out/linux-amd64" "$out/linux-arm64"

go_programs() {
  CGO_ENABLED=0 GOOS=linux GOARCH="$1" go build -buildvcs=false -trimpath \
    -ldflags "-X main.version=$version" -o "$out/linux-$1/" ./cmd/fingers $([ "$1" = arm64 ] || echo ./bench/tasks)
}

# The tool host links the C library of the system, as the job "tools" builds it. The library of the runner is older
# than that of the image.
cross_tools() {
  sudo apt-get update -qq && sudo apt-get install -qq --yes gcc-aarch64-linux-gnu libc6-dev-arm64-cross >/dev/null
}

tool_host() (
  triple="$2-unknown-linux-gnu"
  cd tools &&
    rustup toolchain install --no-self-update &&
    rustup target add "$triple" &&
    CARGO_TARGET_AARCH64_UNKNOWN_LINUX_GNU_LINKER=aarch64-linux-gnu-gcc \
      cargo build --locked --release -p fingers-toolhost --target "$triple" &&
    cp "target/$triple/release/fingers-toolhost" "$out/linux-$1/"
)

# Every program for every platform is there and is made for it.
complete() {
  local arch program machine status=0
  for arch in "${platforms[@]}"; do
    case "$arch" in amd64) machine='x86-64' ;; *) machine='ARM aarch64' ;; esac
    for program in "${programs[@]}"; do
      if ! file --brief "$out/linux-$arch/$program" 2>/dev/null | grep -q "ELF.*$machine"; then
        problem "there is no $program for linux/$arch"
        status=1
      fi
    done
  done
  return "$status"
}

sums() {
  cp bench/tasks/Dockerfile bench/tasks/example/settings.json bench/tasks/example/prices.placeholder.json "$out/" &&
    git rev-parse HEAD >"$out/COMMIT" &&
    (cd "$out" && find . -type f ! -name SHA256SUMS -printf '%P\n' | sort | xargs sha256sum >SHA256SUMS && cat COMMIT SHA256SUMS)
}

# The programs are copied into the container, as docs/built/FX-165.md does it: it mounts no folder.
in_the_image() {
  local name=taskset-check status=0
  docker build --tag taskset-machine - <bench/tasks/Dockerfile || return 1
  docker create --name "$name" --network none taskset-machine sleep 900 >/dev/null || return 1
  docker start "$name" >/dev/null &&
    docker cp "$out/linux-amd64/." "$name:/opt/taskset" &&
    docker exec "$name" /opt/taskset/tasks check &&
    docker exec "$name" /opt/taskset/fingers version &&
    docker exec "$name" sh -c '/opt/taskset/fingers-toolhost </dev/null' &&
    docker exec "$name" sh -c 'test "$(id -u)" != 0' || status=1
  docker rm --force "$name" >/dev/null
  return "$status"
}

step 'Go programs for linux/amd64' go_programs amd64
step 'Go programs for linux/arm64' go_programs arm64
step 'cross compiler' cross_tools
step 'tool host for linux/amd64' tool_host amd64 x86_64
step 'tool host for linux/arm64' tool_host arm64 aarch64
step 'three programs for two platforms' complete
step 'commit and checksums' sums
step 'tasks check in the image' in_the_image

rust_result taskset
