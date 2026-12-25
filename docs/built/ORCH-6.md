# ORCH-6: the repository settings as a file

## What was built

| Part | Where |
| --- | --- |
| The settings this repository should have: general settings, the four rulesets, GitHub Actions with the approval of runs from forks, security | [`.github/repo-settings.json`](../../.github/repo-settings.json) |
| What differs today, and how an administrator applies and reads back the file | this page |

The file changes nothing by itself. An administrator applies it after each merge that changes it. A setting is changed
in the file first, by a pull request, and never only in the browser (GR435).

## How the file is laid out

Each part is the body of one request to the GitHub API, under the API's own field names.

| Part | Request below `repos/veyraco/fingers` |
| --- | --- |
| `repository` | `PATCH` on the repository itself |
| each entry of `rulesets` | `PUT rulesets/<id>`; the name finds the id |
| `actions.permissions` | `PUT actions/permissions` |
| `actions.selected_actions` | `PUT actions/permissions/selected-actions` |
| `actions.workflow` | `PUT actions/permissions/workflow` |
| `actions.fork_pr_contributor_approval` | `PUT actions/permissions/fork-pr-contributor-approval` |
| `actions.artifact_and_log_retention` | `PUT actions/permissions/artifact-and-log-retention` |
| each switch of `security` | `PUT` (on) or `DELETE` (off) of the path with the same name, written with hyphens |

## What differs today

Read on 2026-12-23 with the commands below. Everything the table does not name is already as the file says.

| Setting | Today | In the file |
| --- | --- | --- |
| Description | "Veyra Fingers: the agent engine of Veyra. Go, with Rust sandbox tools." | "The engine that runs every agent's job, step by step" |
| Wiki, projects | on | off: documents live in `docs/`, where they are reviewed |
| Merge methods | merge, squash and rebase | squash only: one commit on `main` for each reviewed pull request |
| Text of a squash commit | from the commits | title and body of the pull request |
| Delete a branch after its merge | off | on |
| Auto-merge, "Update branch" button | off | allowed; since 2026-12-25 auto-merge is off again |
| Ruleset `main`: linear history | not required | required |
| Ruleset `main`: open review threads | do not block a merge | block it |
| Ruleset `main`: merge methods | all three | squash |
| Ruleset `main`: source of the four checks | any app | GitHub Actions only (app 15368), so no other app can report a check as passed |
| Actions that may run | all | those made by GitHub; the workflows use no other |
| Actions pinned to a full commit id | checked by `ci/check-public.sh` | also enforced by GitHub |
| Dependabot alerts | off | on (GR434) |

These already hold and are recorded so that a change is noticed:

- the two rulesets for tags: only the team `releasers` and an owner of the organization create one, and nobody moves or
  deletes one;
- the four required checks `lint`, `test`, `build` and `tools`, no force push to `main` and no deletion of it;
- **runs from forks: every outside contributor needs an approval, for every run (GR393)**;
- the read-only token of a workflow, which cannot approve a pull request;
- secret scanning, push protection and private reporting of vulnerabilities;
- no automatic pull requests with security updates. They come with the first deployment (GR434).

## How an administrator applies it

In bash, with `gh` signed in as an administrator of the repository, on an up-to-date `main`, and while nobody pushes:
between two of the requests a new run may find its actions refused. The commands may be repeated. After a failure,
correct the cause and run all of them again.

```bash
set -euo pipefail
file=.github/repo-settings.json
repo=repos/veyraco/fingers

# send <method> <path> <part of the file>
send() { jq "$3" "$file" | gh api --silent -X "$1" "$repo$2" --input -; }

send PATCH '' .repository
for i in $(jq -r '.rulesets | keys[]' "$file"); do
  name="$(jq -r ".rulesets[$i].name" "$file")"
  id="$(gh api "$repo/rulesets" | jq -r --arg name "$name" '.[] | select(.name == $name) | .id')"
  send PUT "/rulesets/${id:?there is no ruleset with the name $name}" ".rulesets[$i]"
done
send PUT /actions/permissions .actions.permissions
send PUT /actions/permissions/selected-actions .actions.selected_actions
send PUT /actions/permissions/workflow .actions.workflow
send PUT /actions/permissions/fork-pr-contributor-approval .actions.fork_pr_contributor_approval
send PUT /actions/permissions/artifact-and-log-retention .actions.artifact_and_log_retention
for name in vulnerability_alerts automated_security_fixes private_vulnerability_reporting; do
  method="$(jq -r "if .security.$name then \"PUT\" else \"DELETE\" end" "$file")"
  gh api --silent -X "$method" "$repo/${name//_/-}"
done
```

A ruleset that does not exist yet is created with `POST rulesets` and the same body. A ruleset that was renamed or
removed in the file is deleted by hand.

## How it is read back

These commands only read. They print the lines in which the repository (`>`) differs from the file (`<`), and nothing
when both are equal. A setting that cannot be read shows as `null` or `false`, which the file never asks for there, so
it is not taken for equal by mistake.

```bash
file=.github/repo-settings.json
repo=repos/veyraco/fingers
read_json() { local out; if out="$(gh api "$repo$1" 2>/dev/null)"; then echo "$out"; else echo null; fi; }

live="$(jq -n \
  --argjson repository "$(read_json '')" \
  --argjson rulesets "$(for id in $(gh api "$repo/rulesets" --jq '.[].id'); do read_json "/rulesets/$id"; done | jq -s .)" \
  --argjson permissions "$(read_json /actions/permissions)" \
  --argjson selected "$(read_json /actions/permissions/selected-actions)" \
  --argjson workflow "$(read_json /actions/permissions/workflow)" \
  --argjson forks "$(read_json /actions/permissions/fork-pr-contributor-approval)" \
  --argjson retention "$(read_json /actions/permissions/artifact-and-log-retention)" \
  --argjson alerts "$(gh api --silent "$repo/vulnerability-alerts" 2>/dev/null && echo true || echo false)" \
  --argjson fixes "$(read_json /automated-security-fixes)" \
  --argjson reports "$(read_json /private-vulnerability-reporting)" \
  '{$repository, $rulesets,
    actions: {$permissions, selected_actions: $selected, $workflow, fork_pr_contributor_approval: $forks,
      artifact_and_log_retention: $retention},
    security: {vulnerability_alerts: $alerts, automated_security_fixes: $fixes.enabled,
      private_vulnerability_reporting: $reports.enabled}}')"

# Of an object only the fields that the file names are compared, of a list every entry. Entries of a list belong
# together by their name, type or context.
diff <(jq -S '.rulesets |= (map(.rules |= sort_by(.type)) | sort_by(.name))' "$file") \
  <(jq -S --slurpfile file "$file" '
    def ordered: .rulesets |= (map(.rules |= sort_by(.type)) | sort_by(.name));
    def key: if type == "object" then .name // .type // .context else . end;
    def like($want): . as $have
      | if ($want | type) == "object" and ($have | type) == "object"
        then $want | with_entries(.key as $k | .value = ($have[$k] | like($want[$k])))
        elif ($want | type) == "array" and ($have | type) == "array"
        then $have | map(key as $k | like(first($want[] | select(key == $k)) // null))
        else $have end;
    ordered | like($file[0] | ordered)' <<<"$live")
```

## Decisions

- **The rulesets for tags hold for every tag** since 2026-12-25. Before, they named the release tags of that day, and the
  tag of a new module would have been free until somebody added it.
- **The approval has a ruleset of its own,** `main-approval`, since 2026-12-25: one approval of the team `reviewers`. An
  owner of the organization passes it on a pull request, and nobody passes `main`.
- **No setting for forking.** GitHub's switch concerns private repositories; a public one can always be forked. The
  approval of runs and the read-only token are the protection. The same holds for the access of other repositories to
  the actions of this one: GitHub offers no such setting for a public repository.
- **Artifacts and logs are kept for 90 days.** The pages in `docs/built/` name runs as proof, and the limit also covers
  the results of checks. Storage of a public repository costs nothing.
- **Not in the file, because no request sets it:** this repository may hold no secret, no variable with an internal
  address and no deploy key (GR393). The commands above do not read these lists, so an administrator looks at them when
  applying the file (`gh secret list`, `gh variable list`, `gh repo deploy-key list`) and removes every entry.

## What follows from it

- **A required check and its job have the same name.** Whoever renames, adds or removes a job of `ci.yml` changes the
  file in the same pull request, and an administrator updates the ruleset just before that merge. Otherwise pull
  requests wait for a check that never reports.
- A workflow that needs an action from somebody else than GitHub needs an entry in `patterns_allowed` first.
- The artifact of `bench.yml` asks for 30 days and gets 7: the limit of the repository wins. According to GitHub's API
  description the same limit covers logs and check results, so a page that needs a number of a run writes it down.
- A rewrite of the history of `main`, or the removal of a release tag, needs the ruleset lifted by an administrator
  first and restored afterwards.

## How it was tested

There is no new test. The commands that read back were run once against this repository; the table above is their
result. The commands that apply change settings, which is a step of an administrator, so they were run only against a
stand-in for `gh` that prints each request.

## Not covered

- **The check that compares the file with `ci.yml`** (every required name is a job, every job is required). It belongs
  into the scripts under `ci/`, which FX-35 is changing at this time, and follows after it. Until then a reviewer
  compares the names.
- `CONTRIBUTING.md` does not name the file yet, because FX-56 (#61) changes that document at this time. The sentence
  for its section "Continuous integration": "The names of the four checks also stand in `.github/repo-settings.json`;
  a change of a job's name changes that file in the same pull request, and `docs/built/ORCH-6.md` says how it is
  applied."
- Nothing compares the settings on a schedule. A change made in the browser is found when somebody runs the commands.
