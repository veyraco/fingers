# Proposal FX-22-4: the result of an outside change that is settled late

**Status: proposed, not applied.** File touched: `toolcall/earlier.go` (FX-17, now FX-46).

## What is missing

The row of an outside change keeps a short form of its result, because its owner may have forgotten it when the next
attempt asks (FG58). `toolcall` writes it (`storeResult`) when the call ends in the normal way. The engine settles a
row itself in two cases: a stop cut the call off, or another copy began it. It then may learn the result from the
owner, but the short form is private to `toolcall`, so the row says "made" without one. The next attempt has to ask
the owner, and parks when the owner has forgotten.

## The change

`toolcall` exports what it has: `func StoredResult(r port.ToolResult) string`. `engine.settleCall` passes it to
`SettleChange` for a change with `core.ScopeOutside`. `engine.Recovery` (FX-26) needs the same.

## Who is affected

`toolcall` exports one function. `engine/write.go` and the recovery use it. The format does not change.
