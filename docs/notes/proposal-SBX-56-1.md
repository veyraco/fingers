# Proposal: what a repeat of lost commands needs from the contracts

**What changes.** `port.SandboxBroker.Save` takes the position of the files (the turn of the newest ended changing call
times 65536, plus its number), and `SandboxState.Position` returns it. `runstate.Store` gets `NoteSpare` and
`FaultSeconds`, and `RunRow` gets `SpareRecord`.

**Why.** Without the position nobody knows which commands the stored files already hold. Without the record a later
holder does not know that a repeat is owed, and lost time would count against the limits of the run.

**Who is affected.** Every sandbox broker and every run store. The pull request of this job makes the change together
with the in-memory store, the fake broker and the two kits, because the job cannot be done without it.
