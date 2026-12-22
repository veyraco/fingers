#!/usr/bin/env bash
# Regenerates every derived file of the repository:
#   gen/               Go for proto/ (buf, protoc-gen-go, protoc-gen-connect-go)
#   go.mod and go.sum  of every module (go mod tidy)
# ci/lint.sh runs it and fails when the result differs from what is committed.
# Hand-written files in gen/ are kept.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
go_env

failed=0

proto_step() {
  tool buf "github.com/bufbuild/buf/cmd/buf@$BUF_VERSION" || return 1
  tool protoc-gen-go "google.golang.org/protobuf/cmd/protoc-gen-go@$PROTOC_GEN_GO_VERSION" || return 1
  tool protoc-gen-connect-go "connectrpc.com/connect/cmd/protoc-gen-connect-go@$PROTOC_GEN_CONNECT_GO_VERSION" || return 1
  if [ -d gen ]; then
    find gen -type f \( -name '*.pb.go' -o -name '*.connect.go' \) -delete || return 1
  fi
  PATH="$TOOLS_BIN:$PATH" buf generate || return 1
}

mod_step() {
  local m
  # The modules that the generated code imports follow the versions pinned in ci/lib.sh.
  GOFLAGS='' go mod edit \
    -require="google.golang.org/protobuf@$PROTOC_GEN_GO_VERSION" \
    -require="connectrpc.com/connect@$PROTOC_GEN_CONNECT_GO_VERSION" || return 1
  while IFS= read -r m; do
    echo "go mod tidy in $m"
    (cd "$m" && GOFLAGS='' go mod tidy) || return 1
  done < <(modules)
}

step() {
  local name="$1" fn="$2"
  group "generate: $name"
  if ! "$fn"; then
    problem "generate: $name failed"
    failed=1
  fi
  endgroup
}

step "Protobuf (gen/)" proto_step
step "go.mod and go.sum" mod_step

exit "$failed"
