# Proposal FX-198-1: a planned call says who asked for it

Ordered with the job and applied by FX-198.

## What changes
- `port.ToolPlan` gets `Origin port.CallOrigin`. The engine writes it from `port.ToolCall.Origin` after the gateway has
  planned, so that a gateway cannot set it.
- `port.OriginNotKnown` names the value 0: there is no record of who asked.
- `journal.proto`, message `ScriptCall`, gets `uint32 origin = 3`, and `journal.ScriptCall` gets `Origin`.
  `journal.OriginOf` reads the field.

## Why
The engine knows whether a call is the model's, a script's or the host's. A host got that at planning only, so it had to
remember it in memory until the call ran, and lost it with its process.

## Who is affected
A `ToolGateway`, a `SandboxBroker` and a sandbox hook read one more field; none has to. The field is a fact for records and
gives no right.
