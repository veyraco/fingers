# Tools and changes

**Status: contract only.** The tool key, the digest, canonical JSON and `port.ToolGateway` exist; planning and running
calls does not. Decisions: FG20, FG22, FG23, FG32, FG33, FG47, FG51, FG58, FG59, RC19, RC26, RC91, X1.

The engine names no tool in its code. It learns the tools of a run from `port.ToolGateway`. A tool name is what the
model wrote; a tool of another tool server is called `mcp__<server>__<tool>`.

## The effect of a call

A tool declares what it means to repeat a call (`core.EffectKind`): it only reads; it may be repeated; it may be
repeated with a key; it must not be repeated. Reading calls of a turn run together, changing calls one after another
in the model's order.

## Key, digest, row

- **Key.** `core.ToolKey` names one call for ever: organization, run, epoch, turn, and the number of the call in the
  turn. Calls to an owner carry its binary form of 43 bytes; stores and logs keep the text form.
- **Digest.** `core.DigestOf(tool, arguments)`, over arguments that `core.CanonicalJSON` (RFC 8785) brought to one
  spelling.
- **Row.** Before a changing call starts, its row is written under the fence, together with the rows of the other
  changing calls of the turn. A copy that lost its shard writes nothing and starts nothing.

## What the owner of a tool must do

1. A changing call arrives with key, digest and epoch.
2. The first time a key is seen, the owner stores key and digest together with the change, and keeps the first result.
3. The same key with the same digest gets the first result again. Nothing is changed.
4. The same key with another digest is refused.
5. `CloseKey` gives the result when the call was done. Otherwise the owner refuses the key from then on.
6. A key older than the owner's memory gets "expired", never a guess.
7. "Unknown" is allowed only for a call that was already sent to an outside system which gave no answer.

A tool whose owner does not do this is declared as "must not be repeated".

## After a takeover, and in a second attempt

The next holder does not guess what became of a planned call: it asks the owner with `CloseKey`. When the result of a
call that must not be repeated stays unknown, the run parks and a person is asked.

The rows of an order, over all its attempts, say what the agent changed. A second attempt gets the result of a change
that was already made instead of making it twice.

## Labels

A result says whether its content comes from outside (`port.TrustLabel`). The label and the flag "private data was
read" go with the run into later turns, summaries and attempts.
