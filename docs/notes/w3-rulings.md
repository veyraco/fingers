# The rulings GR640 to GR678 in this repository

The jobs of the third wave asked for changes on proposal pages and left open points in their job pages. Each was ruled
under a code. This page says what each ruling changed **in this repository** and which job made the change, in the form of
[w2-rulings.md](w2-rulings.md): it holds no text of a ruling, and where a ruling shows in a document, that document is the
text to read.

"Later" names a job that is not merged yet. "Nothing" means that the ruling changes no file.

| Code | What changed here | Job |
| --- | --- | --- |
| GR640 | Nothing. The state of the proposal in [README.md](README.md) | FX-45; measured before a durable journal store |
| GR641 | `core.FailPoint` and `core.PointErr`; `sim/kernel` and `fake` call it; `docs/architecture/failure-model.md` | FX-45 |
| GR642 | `dialect.Switches.SessionHeaders`; both families refuse a form they do not know; `anthropic_messages` writes `x-session-id` for the form `openrouter`; `docs/architecture/model-step.md`. The hop that calls the functions comes later | FX-45; later FX-24 |
| GR643 | The entry DV-30; `dialect/openaichat/reasoning.go`; `conformance/dialect/engine/openai-reasoning-details.json` | FX-45 |
| GR644 | The entries DV-31 and DV-32 | FX-45 |
| GR645 | The entry DV-33; `docs/architecture/model-step.md`, "Why an answer ended". The two duties of the loop come later | FX-45; later FX-22, FX-27 |
| GR646 | The entries DV-34 and DV-37 | FX-45 |
| GR647 | The entry DV-35, and a test for a blank text beside an image | FX-45 |
| GR648 | The entry DV-36 | FX-45 |
| GR649 | `engine/memory_late.txt` and `engine/sandbox_replaced.txt`; `prompt.MemoryLate` and `prompt.SandboxReplaced`. The notices are sent later | FX-45; later FX-22, FX-28 |
| GR650 | The entry DV-54; `docs/architecture/model-step.md`, "When the system text or the tools change". The new prefix after a change of tools comes later | FX-45; later FX-22, FX-31 |
| GR651 | `engine/earlier_change.txt`, which `toolcall` reads with `texts.Get`; the map, section 4.5 | FX-46 |
| GR652 | Nothing. The state of the proposal in [README.md](README.md) | FX-46 |
| GR653 | The entries DV-38, DV-39 and DV-40; their rows in the map | FX-46 |
| GR654 | The entry DV-42; the number in `limits-and-clock.md` | FX-45 |
| GR655 | The map row `fingers-tools` `text`: terminal codes stay in the output | FX-45 |
| GR656 | `NOTICE`, "Third-party code in the Rust tools" | FX-45 |
| GR657 | `tools/PROTOCOL.md`, the row `limits.maxBytes` | FX-45 |
| GR658 | The entry DV-46; `engine/session_result_missing.txt` and `engine/session_image_missing.txt`, which `session/journal.go` reads. `FromRunRecord`, the text of the facts, and the messages that an edit names come later | FX-45; later FX-24, FX-27, FX-31 |
| GR659 | `engine/compact/api.go`: `PieceInfo.Results`, `ResultInfo`, `PruneEdit.References`, `Saver.ContextRebuilt`; `policy.KeepTokens`; `ee/saving` counts every result; `compaction/no_prior_history.txt`; the entry DV-08. The wiring comes later | FX-45; later FX-27 |
| GR660 | The entries DV-50 to DV-53; one guess in `limits-and-clock.md` | FX-45 |
| GR661 | `ci/check-public.sh` knows `ee/LICENSE`. The comparison changes when the frozen tree is removed | FX-20; later FX-36 |
| GR662 | `dialect.StripLoneSurrogates`, `dialect.Classify` and `dialect.LimitOutput`; the families lose their copies | FX-45 |
| GR663 | `engine/tool_timeout.txt` and the time limit of the file tools; `tools/PROTOCOL.md`, the row `limits.timeoutMs`. The entry DV-20 and the map, section 4.5 | FX-23, FX-45 |
| GR664 | `toolcall/schedule.go`: a stop wins over a refusal, and over a check that failed in a context that has ended; the entry DV-01; `docs/architecture/tools-and-changes.md`. The scenario comes later | FX-17, FX-46; later FX-22 |
| GR665 | Three texts in `conformance/texts/dialect/` and `dialect/texts/`, which both families read; the map, section 4.5 | FX-45 |
| GR666 | The race detector runs on `fake` (`ci/test.sh`); the exception for `session/texts.go` in the README of the texts and in the map; `ARCHITECTURE.md`; the numbers of the jobs in `limits-and-clock.md`; the ids of `conformance/DEVIATIONS.md` that stay unused | FX-45, FX-46 |
| GR667 | `toolcall.Deps.Approve`. The duties of its caller come later | FX-17; later FX-22 |
| GR668 | `toolcall` cuts the body of a result to the size of a journal entry; the row `journal.MaxEntryBytes` in `limits-and-clock.md`. The object store comes later | FX-17, FX-46; later FX-22 |
| GR669 | Ended by GR662 | FX-45 |
| GR670 | Nothing yet: an answer that was cut runs no call | Later FX-22 |
| GR671 | Nothing yet: going on after an approval | Later FX-22 |
| GR672 | Nothing yet: a finished answer that means a long conversation | Later FX-22, FX-27 |
| GR673 | Nothing yet: the memory core and the gap in the journal | Later FX-22 |
| GR674 | Nothing yet: a new prefix when an exact prompt changes | Later FX-31 |
| GR675 | The map row `ee/saving`: the guidelines on saving and the ledger are not ported | FX-45 |
| GR676 | `runstate.EndInput` without the field `Turns` | FX-45 |
| GR677 | `write` follows no link out of the workspace | FX-23 |
| GR678 | `edit` refuses a file that is not UTF-8. The entry DV-66 comes later | FX-23; the entry later |
