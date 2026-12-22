#!/usr/bin/env bash
# The rules "dependencies" and "state" of CONTRIBUTING.md, checked by the program ci/repocheck.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env

status=0
go run ./ci/repocheck imports || status=1
go run ./ci/repocheck state || status=1
exit "$status"
