# Proposal FX-31b-1: a Host says whether it can call the tools of servers

**Status: Accepted, changed, 2026-12-25.** The field came with [FX-31b](../built/FX-31b.md). The change, applied by
[FX-75](../built/FX-75.md): `rpc` itself refuses `mcp_servers` when the field is not set. No record of the protocol gets another form.

## The question

`hello` lists what the program can do. `rpc` always announced `mcp`, for every Host. The program `fingers` has no client for tool servers
and refuses a `configure` with `mcp_servers`. So a caller that believed `hello` would learn only later that it is not so.

## What is added

| Contract | What |
| --- | --- |
| `rpc/api.go` | `About.Servers`: the program can call the tools of `Configure.MCPServers`. Without it `rpc` refuses a `configure` with `mcp_servers`, before `Open` is called, with the code `unsupported` |
| `rpc`, the record `hello` | `mcp` is in `capabilities` only when `Servers` is set, as `browser` is only there with `Browser` |
| `rpc/api.go` | `ErrUnsupported{Reason}`: the answer of a Host or a Session to something that this program never does. The caller gets the code `unsupported` with the reason. `Session.Compact` of `fingers` returns it |
| `rpc/events.go` | `Link.Used(ModelUse)`: what a model call used that brought no answer, such as one for a summary. It gives a record `usage` and counts for the limits, but it is no turn |

The first form of this page left the refusal to the Host. It was changed because `rpc` already refuses the browser and sub-agents in this
way: whoever does not announce a thing refuses it, so no Host can forget it. A caller also read `invalid_command` before, as if the form of
the command were wrong.

## Who is affected

- **Another Host** that has a client for tool servers has to set `Servers`. Until it does, its `hello` does not announce `mcp`, and
  a `configure` with `mcp_servers` is refused before it is opened. It still compiles. When it asks models for summaries, it has to tell
  their use with `Link.Used`, and to ask `Link.Stopped` after it.
- **A caller** reads one capability less from `fingers`. The seven transcripts announce `mcp`; the replay with the Host of this program
  expects it to be missing.
