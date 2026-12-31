#!/usr/bin/env bash
# The lint job. It runs every check and reports all failures at the end, so one run shows
# everything that is wrong.
#
#   1. shellcheck on ci/
#   2. the self-test of the public-repository check
#   3. the public-repository check itself
#   4. the texts the model sees: files and index agree
#   5. generated files are up to date (ci/generate.sh, then compare with the commit)
#   6. gofmt, go vet and staticcheck on every module
#   7. buf lint, and buf breaking against the newest release (ci/breaking.sh)
#   8. the rules of the tree that no compiler checks (ci/repocheck)
#   9. go.work names exactly the modules of the tree
#
# When step 5 finds a difference, the patch that fixes it is written to .ci-out/generated.patch,
# which the workflow keeps as the artifact "generated-patch", and the later steps run on the
# regenerated tree.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"

status=0
fail() {
  problem "$*"
  status=1
}

group "shellcheck"
if command -v shellcheck >/dev/null 2>&1; then
  shellcheck --external-sources --severity=warning ci/*.sh || fail "shellcheck found problems in ci/"
else
  fail "shellcheck is not installed on this machine"
fi
endgroup

group "public repository: self-test"
ci/check-public.sh --self-test || fail "the self-test of ci/check-public.sh failed"
endgroup

group "public repository"
ci/check-public.sh || fail "public-repository rule broken (CONTRIBUTING.md, What must never be committed)"
endgroup

group "model-facing texts"
python3 conformance/texts/check.py || fail "conformance/texts differs from its index (conformance/texts/README.md)"
endgroup

go_env

# The files that ci/generate.sh owns.
generated=(':(glob)**/go.mod' ':(glob)**/go.sum')

ci/generate.sh || fail "a generator failed; see the log above"
if [ -d gen ]; then generated+=(gen); fi

group "generated files: compare with the commit"
if [ -n "$(git status --porcelain -- "${generated[@]}")" ]; then
  mkdir -p .ci-out
  git add --intent-to-add -- "${generated[@]}"
  git diff --binary -- "${generated[@]}" >.ci-out/generated.patch
  git diff --stat -- "${generated[@]}"
  fail "generated files are out of date: apply the artifact 'generated-patch' of this run (CONTRIBUTING.md, Generated files)"
fi
endgroup

group "gofmt"
unformatted="$(git ls-files -z --cached --others --exclude-standard -- '*.go' | xargs -0 gofmt -l)" \
  || fail "gofmt could not read a file"
if [ -n "$unformatted" ]; then
  echo "$unformatted"
  fail "gofmt: the files above are not formatted"
fi
endgroup

group "go vet and staticcheck"
if tool staticcheck "honnef.co/go/tools/cmd/staticcheck@$STATICCHECK_VERSION"; then
  while IFS= read -r m; do
    echo "module $m"
    (cd "$m" && go vet ./...) || fail "go vet failed in $m"
    (cd "$m" && "$TOOLS_BIN/staticcheck" ./...) || fail "staticcheck failed in $m"
  done < <(modules)
else
  fail "staticcheck could not be installed"
fi
endgroup

group "buf lint"
"$TOOLS_BIN/buf" lint || fail "buf lint failed"
endgroup

group "buf breaking: self-test"
ci/breaking.sh --self-test || fail "the self-test of ci/breaking.sh failed"
endgroup

group "buf breaking"
ci/breaking.sh || fail "a Protobuf contract broke against the newest release, or could not be compared (CONTRIBUTING.md, Versions)"
endgroup

group "rules of the tree"
ci/check-imports.sh || fail "a rule on dependencies or state is broken (CONTRIBUTING.md, Rules of the Go tree)"
ci/check-clock.sh || fail "the rule on time and concurrency is broken (CONTRIBUTING.md, Rules of the Go tree)"
go run ./ci/repocheck docs || fail "a contract file has an exported name without its comment (CONTRIBUTING.md, Contracts)"
go run ./ci/repocheck layout || fail "an archive of a Go module could hold the wrong files (docs/built/FX-08.md)"
go run ./ci/repocheck parts || fail "the parts of the race pass do not match the packages of the tree (ci/repocheck/parts.go)"
endgroup

group "go.work"
want="$(modules | while IFS= read -r m; do awk '$1 == "module" { print $2; exit }' "$m/go.mod"; done | sort)"
have="$(GOWORK="$ROOT/go.work" GOFLAGS='' go list -m | sort)" || true
if [ "$want" != "$have" ]; then
  printf 'modules of the tree:\n%s\nmodules in go.work:\n%s\n' "$want" "$have"
  fail "go.work does not name exactly the modules of the repository"
fi
endgroup

if [ "$status" -ne 0 ]; then
  echo "lint: FAILED"
else
  echo "lint: ok"
fi
exit "$status"
