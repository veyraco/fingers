# Proposal FX-31b-1: a Host says whether it can call the tools of servers

**Status: built with [FX-31b](../built/FX-31b.md), waits for a ruling.** One field is added to `rpc.About`. No record of the protocol gets
another form.

## The question

`hello` lists what the program can do. `rpc` always announced `mcp`, for every Host. The program `fingers` has no client for tool servers
and refuses a `configure` with `mcp_servers`. So a caller that believed `hello` would learn only later that it is not so.

## What is added

| Contract | What |
| --- | --- |
| `rpc/api.go` | `About.Servers`: the program can call the tools of `Configure.MCPServers`. Without it `Open` has to refuse them |
| `rpc`, the record `hello` | `mcp` is in `capabilities` only when `Servers` is set, as `browser` is only there with `Browser` |

The other way is that `rpc` refuses `mcp_servers` itself when the field is not set. It is not built: the Host refuses, as before.

## Who is affected

- **Another Host** that has a client for tool servers has to set `Servers`. Until it does, its `hello` no longer announces `mcp`, and a
  caller that looks there sends no servers. Nothing else of it changes, and it still compiles.
- **A caller** reads one capability less from `fingers`. The seven transcripts announce `mcp`; the replay with the Host of this program
  expects it to be missing.
