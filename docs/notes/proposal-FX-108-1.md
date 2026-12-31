# Proposal: a list of runs carries no job handle

**What changes.** `runstate.Store` says that `RunsOfShard`, and every list of runs added to it later, leaves
`RunRow.JobHandle` empty. `Run` and `BeginRun` give the handle. No field, method or stored state changes, so
`ContractVersion` stays.

**Why.** A handle proves the rights of a run, and the runs of a shard belong to many organizations. A store that keeps
handles sealed would otherwise open one for every row of a list, and hand them to readers that need none.

**Who is affected.** Every run store, and every caller that took the handle from a listed row. The pull request of this
job makes the change together with the in-memory store, the engine, recovery and the store suite, because the job cannot
be done without it.
