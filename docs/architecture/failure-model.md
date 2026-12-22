# The failure model

**Status: not built.** This is what the engine must do. A simulator will prove it; it does not exist yet. Decisions:
FG25, FG29 to FG31, FG33, FG57 to FG59, RC74, RC113, AD21.

| Failure | What happens | Lost |
| --- | --- | --- |
| A copy dies while the model answers | The next holder reads the journal and asks again | Part of an answer |
| A copy dies during a tool | A reading call runs again. For a changing call the owner is asked: its result is used, or the call runs under its key. Unknown and not repeatable: a person is asked | Nothing |
| A copy freezes and wakes late | Its writes change nothing, because the epoch has moved on | Nothing |
| A copy is updated | It gives its shards away at the end of a turn | Nothing |
| The provider's stream breaks | The answer is thrown away and asked again, then on the next model of the run's list; then the run parks | Part of an answer |
| A sandbox dies | A new one starts from the last saved files | Files changed since then |
| Memory is late | The run goes on without it, and the model is told | Nothing |
| The limits cannot be asked | Running work goes on for a while, then parks | Nothing |
| The journal cannot be written | A run stops before its next change | Nothing |
| The journal is lost | A new attempt starts from the order and finds the changes that were already made | The run's thinking, not its changes |
| Emergency stop of an agent, a job definition or a provider | The run stops at the start of its next turn | Nothing |

Four invariants follow, and every schedule of the simulator must keep them:

1. One accepted chain of journal entries per run ([journal.md](journal.md)).
2. No change under an old epoch ([ownership.md](ownership.md)).
3. Every changing call with a key happens at most once ([tools-and-changes.md](tools-and-changes.md)).
4. The intervals of a run add up to the time it held its place ([limits-and-clock.md](limits-and-clock.md)).
