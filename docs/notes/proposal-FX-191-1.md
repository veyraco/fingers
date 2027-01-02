# Proposal FX-191-1: no room for a sandbox, and the longest time of a command

Both are additions to `port`, ordered with the job and applied by FX-191.

- `port.ErrNoCapacity{RetryAfter time.Duration}`, returned by value by `SandboxBroker.Bind` when it opened nothing.
- `port.ToolPlan.MaxTime time.Duration`, read by `SandboxBroker.Exec` only, zero for "not said", not part of `Digest`.

A host that implements neither side goes on without a change.
