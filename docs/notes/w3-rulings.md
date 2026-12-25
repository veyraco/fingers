# The rulings GR640 to GR691 in this repository

The jobs of the third wave asked for changes on proposal pages and left open points in their job pages. Each was ruled
under a code. This page says what each ruling changed **in this repository** and which job made the change, in the form of
[w2-rulings.md](w2-rulings.md): it holds no text of a ruling, and where a ruling shows in a document, that document is the
text to read.

"Later" names a job that is not merged yet. "Nothing" means that the ruling changes no file.

| Code | What changed here | Job |
| --- | --- | --- |
| GR640 | Nothing. The state of the proposal in [README.md](README.md) | FX-45; measured before a durable journal store |
| GR641 | `core.FailPoint` and `core.PointErr`; `sim/kernel` and `fake` call it; `docs/architecture/failure-model.md`. The engine has such a point at every write that can fail | FX-45; FX-22 (#52) |
| GR642 | `dialect.Switches.SessionHeaders`; both families refuse a form they do not know; `anthropic_messages` writes `x-session-id` for the form `openrouter`; `docs/architecture/model-step.md`. The hop that calls the functions: `local/model.go` | FX-45, FX-24 |
| GR643 | The entry DV-30; `dialect/openaichat/reasoning.go`; `conformance/dialect/engine/openai-reasoning-details.json` | FX-45 |
| GR644 | The entries DV-31 and DV-32 | FX-45 |
| GR645 | The entry DV-33; `docs/architecture/model-step.md`, "Why an answer ended". The duties of the loop: calls run only after their own stop reasons, and a full window means a conversation that is too long. `engine/compact/control` makes it shorter | FX-45; FX-22 (#52); FX-27 (#59) |
| GR646 | The entries DV-34 and DV-37 | FX-45 |
| GR647 | The entry DV-35, and a test for a blank text beside an image | FX-45 |
| GR648 | The entry DV-36 | FX-45 |
| GR649 | `engine/memory_late.txt` and `engine/sandbox_replaced.txt`; `prompt.MemoryLate` and `prompt.SandboxReplaced`. The engine sends the first one. The second is sent by `engine/sandbox` | FX-45; FX-22 (#52); FX-28 (#57) |
| GR650 | The entry DV-54; `docs/architecture/model-step.md`, "When the system text or the tools change". The new prefix after a change of tools comes later: the tools of a job are fixed for its run, those of a session are not | FX-45; later FX-31 |
| GR651 | `engine/earlier_change.txt`, which `toolcall` reads with `texts.Get`; the map, section 4.5 | FX-46 |
| GR652 | Nothing. The state of the proposal in [README.md](README.md) | FX-46 |
| GR653 | The entries DV-38, DV-39 and DV-40; their rows in the map | FX-46 |
| GR654 | The entry DV-42; the number in `limits-and-clock.md` | FX-45 |
| GR655 | The map row `fingers-tools` `text`: terminal codes stay in the output. The context control removes none either | FX-45; FX-27 (#59) |
| GR656 | `NOTICE`, "Third-party code in the Rust tools" | FX-45 |
| GR657 | `tools/PROTOCOL.md`, the row `limits.maxBytes` | FX-45 |
| GR658 | The entry DV-46; `engine/session_result_missing.txt` and `engine/session_image_missing.txt`, which `session/journal.go` reads. `session.FromRunRecord`; `session.Carry` takes the messages along that an edit names. The text of the facts is made by `engine/compact/facts` with `engine/compaction_*.txt`, for the engine and for `session.FromJournal`. The caller of `Carry` comes later | FX-45, FX-24; FX-27 (#59), FX-53; later FX-31 |
| GR659 | `engine/compact/api.go`: `PieceInfo.Results`, `ResultInfo`, `PruneEdit.References`, `Saver.ContextRebuilt`; `policy.KeepTokens`; `ee/saving` counts every result; `compaction/no_prior_history.txt`; the entry DV-08. `engine/compact/control` calls the `Saver`. A program that gives it `ee/saving` comes later | FX-45; FX-27 (#59); later FX-30 |
| GR660 | The entries DV-50 to DV-53; one guess in `limits-and-clock.md` | FX-45 |
| GR661 | `ci/check-public.sh` knows `ee/LICENSE`, and since the old tree is gone it compares the SHA-256 with a pinned value | FX-20, FX-36 |
| GR662 | `dialect.StripLoneSurrogates`, `dialect.Classify` and `dialect.LimitOutput`; the families lose their copies | FX-45 |
| GR663 | `engine/tool_timeout.txt` and the time limit of the file tools; `tools/PROTOCOL.md`, the row `limits.timeoutMs`. The entry DV-20 and the map, section 4.5. For a cancel, the entry DV-67 | FX-23, FX-45; the entry: FX-47 |
| GR664 | `toolcall/schedule.go`: a stop wins over a refusal, and over a check that failed in a context that has ended; the entry DV-01; `docs/architecture/tools-and-changes.md`. The scenario `cancel-while-hook-refuses-101`, and the results after a stop | FX-17, FX-46; FX-22 (#52) |
| GR665 | Three texts in `conformance/texts/dialect/` and `dialect/texts/`, which both families read; the map, section 4.5 | FX-45 |
| GR666 | The race detector runs on `fake` (`ci/test.sh`); the exception for `session/texts.go` in the README of the texts and in the map; `ARCHITECTURE.md`; the numbers of the jobs in `limits-and-clock.md`; the ids of `conformance/DEVIATIONS.md` that stay unused | FX-45, FX-46 |
| GR667 | `toolcall.Deps.Approve`. The engine keeps one `Deps` while its copy has the run, and calls `Approve` once for each yes | FX-17; FX-22 (#52) |
| GR668 | `toolcall` cuts the body of a result to the size of a journal entry; the row `journal.MaxEntryBytes` in `limits-and-clock.md`. The engine moves the largest results into objects. For the whole output of a sandbox call it stores nothing: the owner of the output does | FX-17, FX-46; FX-22 (#52); FX-28 (#57) |
| GR669 | Ended by GR662 | FX-45 |
| GR670 | The engine: an answer that was cut runs no call | FX-22 (#52) |
| GR671 | The engine: the answer is journaled once, and after an approval only the calls without a result go on | FX-22 (#52) |
| GR672 | The engine knows a finished answer that means a long conversation, and `engine/compact/control` makes it shorter | FX-22 (#52); FX-27 (#59) |
| GR673 | The engine records the memory core, and that it was late. The gap has no field yet: `proposal-FX-22-2.md` | FX-22 (#52); the gap later |
| GR674 | Nothing yet: a new prefix when an exact prompt changes | Later FX-31 |
| GR675 | The map row `ee/saving`: the guidelines on saving and the ledger are not ported | FX-45 |
| GR676 | `runstate.EndInput` without the field `Turns` | FX-45 |
| GR677 | `write` follows no link out of the workspace | FX-23 |
| GR678 | `edit` refuses a file that is not UTF-8. The entry DV-66 | FX-23; the entry: FX-47 |
| GR679 | Three texts of the tools and their host and two notes about a picture are files in `conformance/texts/`; a tool that panicked answers with `engine/tool_internal_error.txt`; the map, section 4.5. The engine reads nothing out of the words of a result | FX-47; FX-22 (#52) |
| GR680 | `conformance/texts/tools/write/success.txt` and its entry in the index are repaired, and `write` reads the file | FX-47 |
| GR681 | The entries DV-62 to DV-65; their rows in the map | FX-47 |
| GR682 | `read` sends no picture with a side above 8,000 pixels or without a size that can be read; DV-62; `tools/PROTOCOL.md`; the map, section 7. A request that is refused because of its pictures ends the attempt. A request with more than 20 pictures comes later | FX-47; FX-22 (#52); later FX-52 |
| GR683 | `tools/PROTOCOL.md`: what a client may rely on, without the remarks on what was not built. The engine waits longer than the time limit of a tool | FX-47; FX-22 (#52) |
| GR684 | `engine/edit_not_utf8.txt`, which `edit` reads; the entry DV-66 | FX-47 |
| GR685 | The entry DV-67; `cancel` and `close` in `tools/PROTOCOL.md`; a test. What the engine records when a stop comes too late for a change | FX-47; FX-22 (#52) |
| GR686 | `runstate.Store.ShardsOf`; the holder before and the time of the release in `ShardRow` and `ShardGrant`; `ShardGrant.Takeover`; `CheckCrash` accepts the caller's own id. `shard` checks with one call and adopts a found shard with its full grant. `HolderOf` stays, for `Wake` only: the keeper and the engine do not call it. `docs/architecture/ownership.md`. The engine passes the grant of a shard on as it came. After a planned hand-over recovery ends the held time at the release | FX-48; FX-22 (#52); FX-26 (#60) |
| GR687 | `Keeper.Drain` tells the other copies first and gives its shards away 3.5 s later; a copy below its part looks often for a while; `docs/architecture/ownership.md` and `limits-and-clock.md`. In the engine, runs go on until their shard is lost. The time a run waits for the longest turn of its shard is measured later | FX-48; FX-22 (#52); later FX-33 |
| GR688 | Nothing: three numbers of `shard` stay guesses until they are measured | Later FX-32, FX-33 |
| GR689 | The numbers of `shard` and of the tools and their host in `limits-and-clock.md` | FX-47 |
| GR690 | Remarks that were no longer true: `README.md`, `docs/architecture/sandbox.md`, comments of the Rust code, the state of the proposals | FX-47 |
| GR691 | A test that a search does not follow the user's Git settings; `local.StartToolHost` refuses to run as root; the engine calls `dialect.Fit` before each piece. The other points are duties of later jobs or stay as they are | FX-47, FX-24; FX-22 (#52); later FX-30, FX-33 |
