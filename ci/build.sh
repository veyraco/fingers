#!/usr/bin/env bash
# The build job.
#
#   1. every package of every module compiles for linux/amd64, linux/arm64 and darwin/arm64;
#      nothing is run
#   2. static linux/amd64 binaries of cmd/... and bench/... go to bin/linux-amd64/
#   3. the Rust twins of benchmarks are checked, built and compared with their Go programs (ci/twins.sh)

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env
export CGO_ENABLED=0

status=0
fail() {
  problem "$*"
  status=1
}

out="$ROOT/bin/linux-amd64"
mkdir -p "$out"
version="$(git describe --tags --match 'v*' --always --dirty)"

while IFS= read -r m; do
  group "compile $m"
  for target in linux/amd64 linux/arm64 darwin/arm64; do
    echo "$target"
    (cd "$m" && GOOS="${target%/*}" GOARCH="${target#*/}" go build -gcflags=-e -buildvcs=false ./...) \
      || fail "$target: the build failed in $m"
  done
  endgroup

  for dir in cmd bench; do
    if [ ! -d "$m/$dir" ]; then continue; fi
    group "binaries of $m/$dir"
    mains=()
    while IFS= read -r pkg; do
      if [ -n "$pkg" ]; then mains+=("$pkg"); fi
    done < <(cd "$m" && go list -f '{{if eq .Name "main"}}{{.ImportPath}}{{end}}' "./$dir/...")
    if [ "${#mains[@]}" -gt 0 ]; then
      printf '%s\n' "${mains[@]}"
      (cd "$m" && GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath \
        -ldflags "-X main.version=$version" -o "$out/" "${mains[@]}") || fail "the binaries of $m/$dir failed"
    fi
    endgroup
  done
done < <(modules)

ci/twins.sh || fail "a Rust twin of a benchmark failed"

ls -l "$out"
if [ "$status" -ne 0 ]; then
  echo "build: FAILED"
else
  echo "build: ok"
fi
exit "$status"
