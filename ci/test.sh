#!/usr/bin/env bash
# The test job: the Go tests. They are fast and use no database, no container and no network.
#
# There is no Go module yet, so the one test file, which uses the standard library only, is named here. With a go.mod
# at the root this becomes `go test ./...`.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"

if GO111MODULE=off go test -count=1 -v ./conformance/format_test.go; then
  echo "test: ok"
else
  problem "a Go test failed"
  echo "test: FAILED"
  exit 1
fi
