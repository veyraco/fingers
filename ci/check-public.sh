#!/usr/bin/env bash
# Checks the rules of a public repository (CONTRIBUTING.md, "What must never be committed").
#
#   ci/check-public.sh              check the tree (tracked files, and new files not yet added)
#   ci/check-public.sh --self-test  prove that every rule rejects its samples
#
# A finding is printed as path:line and the name of the rule, never as the matching text: the
# log of a public run is public too, and the text may be a key.
#
# Patterns are POSIX extended regular expressions. Patterns and samples are written in pieces
# ('ab''cd'), so that this file does not break its own rules.

# shellcheck source=ci/lib.sh
. "$(dirname "$0")/lib.sh"
export LC_ALL=C

# --- Where a rule looks ------------------------------------------------------------------

# Every file outside the frozen TypeScript tree. LICENSE and NOTICE hold upstream's notice, and
# ee/LICENSE is a copy of a frozen file (check_licences compares the two).
in_tree=(. ':(exclude)legacy' ':(exclude)LICENSE' ':(exclude)NOTICE' ':(exclude)ee/LICENSE')
# As above, without files that quote the legacy behaviour on purpose.
in_code=("${in_tree[@]}" ':(exclude)conformance' ':(exclude)docs/port')
# Not only the workflows: every file that a workflow could run or include from there.
in_workflows=(.github)
# Everything, the frozen tree included, except the frozen files that hold made-up keys and
# passwords to test their redaction. Each value was read and is not a real one.
in_all=(.
  ':(exclude)legacy/ts/packages/ai/test/google-vertex-api-key-resolution.test.ts'
  ':(exclude)legacy/ts/packages/coding-agent/src/core/veyra/connection-provider.ts'
  ':(exclude)legacy/ts/packages/coding-agent/test/bug-report.test.ts'
  ':(exclude)legacy/ts/packages/coding-agent/test/keychain-credentials.test.ts'
  ':(exclude)legacy/ts/packages/coding-agent/test/memory-project.test.ts'
  ':(exclude)legacy/ts/packages/coding-agent/test/telemetry.test.ts'
  ':(exclude)legacy/ts/scripts/check-secrets.mjs'
  ':(exclude)legacy/ts/scripts/check-secrets.test.mjs')

# scope sets the array "spec" to the paths of a scope name.
scope() {
  case "$1" in
    tree) spec=("${in_tree[@]}") ;;
    code) spec=("${in_code[@]}") ;;
    workflows) spec=("${in_workflows[@]}") ;;
    all) spec=("${in_all[@]}") ;;
    *) problem "unknown scope $1"; exit 2 ;;
  esac
}

# --- The rules ---------------------------------------------------------------------------

names=() scopes=() cases=() patterns=() allows=()

# rule <name> <scope> <case: exact|any> <pattern> [<allowed>]
# <allowed> is a pattern for a whole match that is fine; its case is ignored.
rule() {
  names+=("$1") scopes+=("$2") cases+=("$3") patterns+=("$4") allows+=("${5:-}")
}

# Secrets.
rule 'key of a cloud or code host' all exact \
  '(AK''IA|AS''IA)[0-9A-Z]{16}|gh''[pousr]_[A-Za-z0-9]{30,}|github''_pat_[A-Za-z0-9_]{40,}|glp''at-[A-Za-z0-9_-]{20,}|AI''za[0-9A-Za-z_-]{35}|ya''29\.[0-9A-Za-z_-]{20,}|GOC''SPX-[0-9A-Za-z_-]{20,}|np''m_[A-Za-z0-9]{36}|h''vs\.[A-Za-z0-9_-]{20,}'
rule 'key of a model provider' all exact \
  '(^|[^A-Za-z0-9])s''k-[A-Za-z0-9_-]{32,}|(^|[^A-Za-z0-9_])h''f_[A-Za-z0-9]{30,}'
rule 'key of a payment, mail or chat service' all exact \
  '[rs]k_li''ve_[0-9A-Za-z]{16,}|(^|[^A-Za-z0-9_])r''e_[A-Za-z0-9]{8}_[A-Za-z0-9]{20,}|xo''x[abposr]-[A-Za-z0-9-]{10,}'
rule 'private key' all exact \
  '-----BEG''IN ([A-Z0-9]+ )*PRIVATE KEY|AGE-SEC''RET-KEY-1[0-9A-Z]{20,}'
rule 'signed token' all exact \
  'ey''J[A-Za-z0-9_-]{15,}\.ey''J[A-Za-z0-9_-]{15,}\.[A-Za-z0-9_-]{10,}'
rule 'password in an address' all exact \
  ':/''/[A-Za-z0-9._-]+:[A-Za-z0-9._%-]{6,}@[A-Za-z0-9]'

# Personal data. Only example domains and GitHub's own no-reply addresses are fine.
rule 'e-mail address' tree exact \
  '[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}' \
  '[^@]+@([a-z0-9.-]+\.)?(example\.(com|org|net)|example|test|invalid)|[^@]+@users\.noreply\.github\.com|git@github\.com'

# Internal addresses and private repositories.
rule 'internal host name' tree any \
  '[a-z0-9.-]+\.vey''ra\.(so|email|markets|directory|localhost)|[a-z0-9-]+\.svc\.clus''ter\.local|[a-z0-9-]+\.or''b\.local' \
  '(docs|www)\.veyra\.so'
rule 'private network address' tree exact \
  '(^|[^0-9.])(10(\.[0-9]{1,3}){3}|192\.168(\.[0-9]{1,3}){2}|172\.(1[6-9]|2[0-9]|3[01])(\.[0-9]{1,3}){2})([^0-9.]|$)'
rule 'path of a developer machine or a runner' tree exact \
  '/Us''ers/[A-Za-z]|/home/run''ner'
rule 'private repository' tree any \
  'veyra''co/[a-z0-9._-]+' \
  'veyraco/fingers(\.git|\.)?'
rule 'private planning folder' tree any \
  'doc/pl''ans/|canvas-mir''ror'

# Business of the platform that runs Fingers. In Fingers, say "held time" or "active time".
rule 'platform metering' tree any \
  'agent[-_ ]?(ho''urs?|sec''onds)|agent[-_ ]?sec''ond([^a-z]|$)|agent[-_ ]?(h''r|se''c)s?([^a-z]|$)'
rule 'platform metering, inside a longer name' tree exact \
  '[aA]gent(Sec''ond|Se''c|H''r)s?[A-Z0-9_]'
rule 'platform billing' tree any \
  'inv''oices?([^a-z]|$)|price[-_ ]?li''st|credits?[-_ ]per[-_ ]pl''an|cost[-_ ]?rec''ord'
rule 'private database schema' tree exact \
  'CREATE (TAB''LE|KEYSP''ACE|POL''ICY)'
rule 'name of an earlier product' code exact \
  'Veyra (Ha''nds|Br''ain|Ey''es|Conn''ect)|(^|[^A-Za-z])(Br''ain|Ey''es)([^A-Za-z]|$)|(HA''NDS|BR''AIN|EY''ES)_[A-Z]'

# Workflows: this repository is public, so its jobs run on GitHub-hosted runners only, use no
# secret and pin every action to a commit. YAML lets a key stand in quotes and spaces stand before
# its colon, and an expression reads a secret with a dot or with a bracket.
rule 'runner that is not ubuntu-24.04' workflows exact \
  '["'"'"']?runs-''on["'"'"']?[[:space:]]*:.*' \
  'runs-on: ubuntu-24\.04'
rule 'action that is not pinned to a commit' workflows exact \
  'us''es:[ ]*[^ ]+' \
  'uses:[ ]*([^ ]+@[0-9a-f]{40}|\./[^ ]*)'
rule 'secret or trusted trigger in a workflow' workflows exact \
  'secr''ets[[:space:]]*(\.|\[)|pull_request_tar''get|workflow_r''un:|secrets: inh''erit'

# Files that must not exist outside legacy/ts, whatever they hold.
forbidden_file='(^|/)[^/]*\.(ts|tsx|mts|cts|js|jsx|mjs|cjs|sql|cql|pem|p12|pfx|key)$|(^|/)(package\.json|package-lock\.json|sqlc\.yaml|Chart\.yaml|values[^/]*\.yaml|kubeconfig[^/]*|id_(rsa|ed25519|ecdsa)|\.env(\.[^/]*)?)$'
# An action of our own could hide a step from the rules on workflows, so there is none, in the
# frozen tree either.
action_file='(^|/)action\.ya?ml$'
max_bytes=5000000

# The licence stays word for word: this is the Git object id of its content.
licence_id=9f19b7999f7a8ce17dbd79dfc66bf60d511dfdfe

# --- Matching ----------------------------------------------------------------------------

# drop_allowed reads path:line:match lines and prints path:line of those that are findings.
drop_allowed() {
  if [ -n "$1" ]; then
    { grep -viE "^[^:]*:[0-9]+:($1)\$" || true; } | cut -d: -f1,2
  else
    cut -d: -f1,2
  fi
}

# text_hits <rule index> <text> succeeds when the rule rejects the text.
text_hits() {
  local options=(-o -E) found
  if [ "${cases[$1]}" = any ]; then options+=(-i); fi
  found="$({ printf '%s\n' "$2" | grep "${options[@]}" -e "${patterns[$1]}" || true; } \
    | sed 's/^/text:1:/' | drop_allowed "${allows[$1]}")"
  [ -n "$found" ]
}

# files <scope> lists the files of a scope.
files() {
  local spec=()
  scope "$1"
  git -c core.quotepath=off ls-files --cached --others --exclude-standard -- "${spec[@]}"
}

# forbidden <path> succeeds when a file of that name may not exist outside legacy/ts.
forbidden() {
  [[ "$1" =~ $forbidden_file || "$1" =~ $action_file ]]
}

# --- Self-test ---------------------------------------------------------------------------

rejected=()

# reject <rule name> <text>: the named rule must reject the text.
reject() {
  local i
  for i in "${!names[@]}"; do
    if [ "${names[$i]}" = "$1" ]; then
      rejected[i]=1
      if ! text_hits "$i" "$2"; then
        problem "self-test: rule '$1' accepts a sample it must reject: $2"
        status=1
      fi
      return 0
    fi
  done
  problem "self-test: there is no rule '$1'"
  status=1
}

# accept <text>: no rule may reject the text.
accept() {
  local i
  for i in "${!names[@]}"; do
    if text_hits "$i" "$1"; then
      problem "self-test: rule '${names[$i]}' rejects a sample it must accept: $1"
      status=1
    fi
  done
}

# in_scope <scope> <path> succeeds when a file of that path would be in the scope. The path is
# written into an index of its own; the tree and its index are not touched.
in_scope() {
  local spec=() dir found
  scope "$1"
  dir="$(mktemp -d)"
  found="$(
    export GIT_INDEX_FILE="$dir/index"
    git update-index --add --cacheinfo "100644,$licence_id,$2"
    git ls-files --cached -- "${spec[@]}"
  )"
  rm -rf "$dir"
  [ "$found" = "$2" ]
}

self_test() {
  local i path
  local a20=abcdefghij0123456789
  local a40=$a20$a20

  reject 'key of a cloud or code host' 'AK''IAABCDEFGHIJKLMNOP'
  reject 'key of a cloud or code host' 'gh''p_'"$a40"
  reject 'key of a cloud or code host' 'github''_pat_'"$a40"
  reject 'key of a cloud or code host' 'glp''at-'"$a20"
  reject 'key of a cloud or code host' 'AI''za'"$a40"
  reject 'key of a cloud or code host' 'np''m_'"$a40"
  reject 'key of a cloud or code host' 'h''vs.'"$a20"
  reject 'key of a model provider' 'key=s''k-ant-api03-'"$a40"
  reject 'key of a model provider' 's''k-proj-'"$a40"
  reject 'key of a model provider' 'h''f_'"$a40"
  reject 'key of a payment, mail or chat service' 's''k_live_'"$a20"
  reject 'key of a payment, mail or chat service' 'r''e_abcd1234_'"$a40"
  reject 'key of a payment, mail or chat service' 'xo''xb-'"$a20"
  reject 'private key' '-----BEG''IN PRIVATE KEY-----'
  reject 'private key' '-----BEG''IN OPENSSH PRIVATE KEY-----'
  reject 'signed token' 'ey''J'"$a20"'.ey''J'"$a20"'.'"$a20"
  reject 'password in an address' 'postgres:/''/admin:hunter2hunter2@db'
  reject 'e-mail address' 'write to first.last''@''company.io'
  reject 'internal host name' 'https://vault.vey''ra.so/ui'
  reject 'internal host name' 'https://api.vey''ra.localhost'
  reject 'internal host name' 'http://runs.prod.svc.clus''ter.local:8080'
  reject 'private network address' 'connect to 10.0.''12.7'
  reject 'private network address' '192.168.''1.4'
  reject 'path of a developer machine or a runner' 'open /Us''ers/someone/x'
  reject 'path of a developer machine or a runner' '/home/run''ner/work'
  reject 'private repository' 'github.com/veyra''co/intelligence/engines'
  reject 'private repository' 'github.com/veyra''co/fingers-scratch'
  reject 'private planning folder' 'see doc/pl''ans/2026'
  reject 'platform metering' 'one agent ho''ur'
  reject 'platform metering' 'AGENT_HO''URS'
  reject 'platform metering' 'agent-se''cond'
  reject 'platform metering' 'agentSe''conds'
  reject 'platform metering' 'agent_se''cs = 3'
  reject 'platform metering, inside a longer name' 'CapAgentSe''condLimit'
  reject 'platform metering, inside a longer name' 'agentSe''cUsed'
  reject 'platform billing' 'the next inv''oice'
  reject 'platform billing' 'price li''st'
  reject 'platform billing' 'credits per pl''an'
  reject 'platform billing' 'type CostRec''ord struct'
  reject 'private database schema' 'CREATE TAB''LE runs ('
  reject 'private database schema' 'CREATE KEYSP''ACE k'
  reject 'name of an earlier product' 'Veyra Ha''nds'
  reject 'name of an earlier product' 'signs in with Veyra Conn''ect'
  reject 'name of an earlier product' 'the Br''ain provider'
  reject 'runner that is not ubuntu-24.04' '    runs-''on: ubuntu-latest'
  reject 'runner that is not ubuntu-24.04' '    runs-''on: [self-hosted, linux]'
  reject 'runner that is not ubuntu-24.04' '    runs-''on:'
  reject 'runner that is not ubuntu-24.04' '    "runs-''on": self-hosted'
  reject 'runner that is not ubuntu-24.04' "    'runs-""on': self-hosted"
  reject 'runner that is not ubuntu-24.04' '    runs-''on : self-hosted'
  reject 'action that is not pinned to a commit' '- us''es: actions/checkout@v7'
  reject 'secret or trusted trigger in a workflow' 'token: ${{ secr''ets.TOKEN }}'
  reject 'secret or trusted trigger in a workflow' "token: \${{ secr""ets['TOKEN'] }}"
  reject 'secret or trusted trigger in a workflow' "token: \${{ secr""ets ['TOKEN'] }}"
  reject 'secret or trusted trigger in a workflow' 'token: ${{ secr''ets .TOKEN }}'
  reject 'secret or trusted trigger in a workflow' '  pull_request_tar''get:'

  for i in "${!names[@]}"; do
    if [ -z "${rejected[i]:-}" ]; then
      problem "self-test: rule '${names[$i]}' has no sample"
      status=1
    fi
  done

  accept 'module github.com/veyraco/fingers'
  accept 'git clone git@github.com:veyraco/fingers.git'
  accept 'https://docs.veyra.so/en/fingers/ and https://veyra.so'
  accept 'Co-Authored-By: Someone <1+someone@users.noreply.github.com>'
  accept 'user@example.com'
  accept 'the agent secures the file; the agent held it for 3 seconds'
  accept 'a Connect handler of engine.proto over connectrpc.com'
  accept 'the shell hands the call to the runner'
  accept 'task-with-a-very-long-kebab-case-name-that-is-no-key'
  accept 'version 1.10.0.1 listens on 127.0.0.1:8080'
  accept '    runs-on: ubuntu-24.04'
  accept '- uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1'

  for path in .github/workflows/ci.yml .github/actions/setup/run.sh .github/other.yml; do
    if ! in_scope workflows "$path"; then
      problem "self-test: the rules on workflows do not look at $path"
      status=1
    fi
  done

  for path in web/index.ts package.json runstate/sql/0001.sql deploy/values-prod.yaml .env certs/server.key \
    web/app.js web/app.jsx ci/run.mjs ci/run.cjs action.yml .github/actions/setup/action.yml tools/x/action.yaml; do
    if ! forbidden "$path"; then
      problem "self-test: file $path is accepted"
      status=1
    fi
  done
  for path in core/run.go tools/Cargo.toml conformance/loop/a.json buf.yaml docs/keys.md ci/lint.sh \
    conformance/texts/extract.py .github/workflows/reusable.yml docs/transaction.yml; do
    if forbidden "$path"; then
      problem "self-test: file $path is rejected"
      status=1
    fi
  done
}

# --- The check of the tree ---------------------------------------------------------------

# check_text applies every rule to the contents and to the names of the files of its scope.
check_text() {
  local i code options found path spec=()
  for i in "${!names[@]}"; do
    scope "${scopes[$i]}"
    options=(-n -I -o -E --no-color --untracked)
    if [ "${cases[$i]}" = any ]; then options+=(-i); fi
    code=0
    found="$(git grep "${options[@]}" -e "${patterns[$i]}" -- "${spec[@]}")" || code=$?
    if [ "$code" -gt 1 ]; then
      problem "rule '${names[$i]}' could not run (git grep: $code)"
      exit 2
    fi
    if [ -n "$found" ]; then
      while IFS= read -r path; do
        problem "$path: ${names[$i]}"
        status=1
      done < <(printf '%s\n' "$found" | drop_allowed "${allows[$i]}" | sort -u)
    fi
    while IFS= read -r path; do
      if [ -n "$path" ] && text_hits "$i" "$path"; then
        problem "$path: the file name breaks the rule: ${names[$i]}"
        status=1
      fi
    done < <(files "${scopes[$i]}" | grep -iE -e "${patterns[$i]}" || true)
  done
}

check_files() {
  local path size
  while IFS= read -r path; do
    if forbidden "$path"; then
      problem "$path: this kind of file does not belong here (CONTRIBUTING.md)"
      status=1
    fi
    if [ -f "$path" ]; then
      size="$(wc -c <"$path")"
      if [ "$size" -gt "$max_bytes" ]; then
        problem "$path: larger than $max_bytes bytes"
        status=1
      fi
    fi
  done < <(files tree)
  while IFS= read -r path; do
    problem "$path: this repository has no action of its own, in the frozen tree either"
    status=1
  done < <(git ls-files --cached --others --exclude-standard -- legacy | grep -E -e "$action_file" || true)
}

check_licences() {
  local path
  if [ ! -f LICENSE ] || [ "$(git hash-object LICENSE)" != "$licence_id" ]; then
    problem "LICENSE is missing or changed: it stays word for word"
    status=1
  fi
  for path in NOTICE README.md; do
    if ! grep -q 'PI coding agent by Mario Zechner' "$path"; then
      problem "$path does not name the project Fingers is derived from"
      status=1
    fi
  done
  # Files under an ee/ folder have their own licence, which must lie beside them.
  for path in ee legacy/ts/ee; do
    if [ -d "$path" ] && [ ! -f "$path/LICENSE" ]; then
      problem "$path/LICENSE is missing"
      status=1
    fi
  done
  # The rules on text do not look at ee/LICENSE, so it may hold nothing but the frozen text.
  if [ -f ee/LICENSE ] && [ -f legacy/ts/ee/LICENSE ] && ! cmp -s ee/LICENSE legacy/ts/ee/LICENSE; then
    problem "ee/LICENSE differs from legacy/ts/ee/LICENSE: it is a copy, word for word"
    status=1
  fi
}

status=0
case "${1:-}" in
  --self-test)
    self_test
    what='check-public self-test'
    ;;
  '')
    check_licences
    check_files
    check_text
    what='check-public'
    ;;
  *)
    problem "usage: ci/check-public.sh [--self-test]"
    exit 2
    ;;
esac
if [ "$status" -eq 0 ]; then echo "$what: ok"; else echo "$what: FAILED"; fi
exit "$status"
