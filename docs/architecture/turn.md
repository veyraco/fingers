# One turn

**Status: contract only.** The types a turn is written with exist; nothing runs one yet.

A run is one attempt of a job order (FG9). It works in turns: one model call and the tool calls the model
asked for. Decisions: FG17 to FG27, FG31, FG33, RC19.

| Step | Work | Contract |
| --- | --- | --- |
| 1 Check | Stop and steer messages, the lease, taken-away rights, emergency stop, limits, repeated calls. From memory only | `journal.Signals`, `core.Clock`, `port.Access`, `port.Definitions` |
| 2 Build | The fixed prefix and the finished message pieces are put in line. Nothing is encoded again | `dialect.Family` |
| 3 Send | One model step | `port.ModelStepper` |
| 4 Read | The stream becomes neutral events. A broken answer is thrown away; half a tool call never runs | `dialect.StreamReader`, `port.StepStream` |
| 5 Record | The answer goes into the journal and, at the same moment, one row for every changing call into the run store | `journal.Store`, `runstate.Store.PlanChanges` |
| 6 Tools | Reading calls run together; changing calls run one after another in the model's order | `port.ToolGateway` |
| 7 Record | The results go into the journal | `journal.Store` |

## The order of the prompt

Tools; the stable parts in the order of `dialect.StableKind`, with a cache mark after the shared ones; the memory
core, with a second mark; then the order, the messages, and a mark that moves with the end (FG17). Everything up to
the second mark is fixed for the whole run. A change is a new message at the end, never an edit.
