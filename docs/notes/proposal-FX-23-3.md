# Proposal FX-23-3: `tools/PROTOCOL.md` after the host is built

**Status: accepted (GR683).** Applied by FX-47, in some places with other words. Contract file touched:
`tools/PROTOCOL.md`. No message and no rule changes. The page is frozen from the tag `tools-v0.1.0` on.

## What is out of date

1. The paragraph **State of today** says that the host answers every `exec` with `not implemented`. It no longer does.
   Proposed: remove the paragraph.
2. The marks *(FX-23)* and *(FX-18, FX-23)* say that a rule is still to be built. All of them are built. Proposed: remove
   the marks.

## What the page leaves open, and what the host does

A second host, for example a sandbox runner, has to choose too. Proposed: one sentence each.

| Question | `fingers-toolhost` |
| --- | --- |
| Does the time a call waits for its turn count for `limits.timeoutMs`? | No. The time starts with the call |
| How many calls run, and what happens to more? | 16 run and 256 wait. A further one gets an `error` result, does not run, and may be sent again under its id |
| How large is the store of results? | 256 results and 64 MiB together. The oldest one is dropped first |
| Does a client that reads slowly lose results? | No. Updates over 1 MiB are left out. When 64 MiB of results wait, the calls wait with them |
| What does a cancelled call store? | Its answer, like any other. The same `exec` again gets it, and nothing runs |

## Who is affected

Whoever writes a client or a second host from this page.

## If it is refused

The page keeps two wrong remarks. The host stays as it is.
