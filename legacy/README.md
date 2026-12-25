# The frozen TypeScript tree

`ts/` holds Fingers as it was before the rewrite in Go and Rust, moved here from the root of the repository
without a change to any file. One file has left the tree since: the JSON Schemas of managed RPC,
`packages/coding-agent/src/modes/rpc/managed/contract-schemas.ts`, are `conformance/rpc/contract.json` now, so the old
code of managed RPC does not run from here any more.

**It is a reference, not a product.** It gets no features, no fixes, no releases and no CI. It leaves `main`
when the Go command line reproduces its recorded behaviour; the tag `legacy-ts-final` will then mark the last
commit that has it.

## What it is for

- Reading: it is the source that the Go and Rust code is ported from.
- Recording: a workflow that is started by hand runs it to record what it does, as files under `conformance/` that the
  new code is tested against. The recorder scripts are the only addition, under `ts/extract/`. See "Recording the old
  behaviour" in [CONTRIBUTING.md](../CONTRIBUTING.md).

## How to read it

| Path | Content |
| --- | --- |
| `ts/packages/agent/` | The agent loop |
| `ts/packages/ai/` | Model providers, streams, JSON repair |
| `ts/packages/coding-agent/` | The command line, tools, sessions, compaction, managed RPC |
| `ts/packages/schema/` | Schema validation and argument coercion |
| `ts/packages/{mcp,codemode,tui,telemetry,evals}/` | MCP client, script execution, terminal interface, telemetry, evaluations |
| `ts/ee/` | Token saving, sub-agents and other parts under [their own licence](ts/ee/LICENSE) |
| `ts/scripts/`, `ts/docker/`, `ts/manifest/` | Build, release and packaging of the old version |

- The history came along: `git log --follow legacy/ts/<path>` shows a file's commits from before the move.
- Paths inside the tree are written as if `ts/` were the root of the repository. The licence of the tree is the
  `LICENSE` file at the real root.
- The old workflows, banners and product marks were removed, so some links and images in the old documents no
  longer work. A few old scripts and tests read those files or ask Git for the repository root; they do not
  work from here.
- Its documents describe the old version, its packages and its services. They say nothing about the new one.
