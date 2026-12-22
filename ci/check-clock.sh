#!/usr/bin/env bash
# The rule "time and concurrency" of CONTRIBUTING.md, checked by the program ci/repocheck.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env

exec go run ./ci/repocheck clock
