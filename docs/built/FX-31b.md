# FX-31b: the program `fingers`

A person can now run an agent on their own machine, and another program can lead one: `cmd/fingers` puts the engine, its
compaction and context control and the tools of this machine behind three commands. Part 1, the protocol, is
[FX-31](FX-31.md).

| Command | What it does |
| --- | --- |
| `fingers run [flags] <task>` | One task to its end. The last answer goes to standard output, everything else to standard error |
| `fingers run -json [flags] <task>` | The same, with every event as one line of JSON. The first line is the header of the session |
| `fingers chat [flags]` | A conversation, one line at a time. What is typed while the agent works steers it ([FX-150](FX-150.md)) |
| `fingers rpc -managed [flags]` | Another program leads the agent over standard input and output |
| `fingers session show <file>` | The conversation of a session file, as text |
| `fingers session export [-out <file>] <file>` | A clean session file of the newest version. It never replaces a file, and refuses a damaged one |

The exit code is 0, 1 when something failed, 2 when the command line or the settings are wrong, and 3 when a limit of the person ended
`run` or `chat` ([FX-150](FX-150.md)).

## Settings

Settings come from flags and from the one file that `-config` names. A flag wins. Nothing else is looked for: there is no folder of
settings, no extension and no package. A member that the file format does not know is an error.

```json
{
  "tool_host": "/usr/local/bin/fingers-toolhost",
  "models": [
    {
      "provider": "anthropic", "id": "claude-sonnet-4-5", "name": "Claude Sonnet 4.5", "family": "anthropic_messages",
      "base_url": "https://api.anthropic.com", "key_env": "ANTHROPIC_API_KEY", "window": 200000, "max_output": 8192,
      "cost": { "input": 3, "output": 15, "cacheRead": 0.3, "cacheWrite": 3.75 }
    }
  ]
}
```

`key_env` names the variable with the key and never holds the key. The prices are US dollars for a million tokens; without them the
cost is not known. Other members: `work_dir` (for `run` and `chat`; the managed mode works in `configure.workspace`), `shell`, `env`, `saver`, and for a model `compact_at`, `max_tokens_field` and `images` (the model takes pictures; without it none is sent; the host of the managed mode sets it too, see [FX-151](FX-151.md)).
The limits `max_time`, `max_cost_usd` and `max_model_calls` of `run` and `chat` are described in [FX-150](FX-150.md).
`-unattended` is a flag and no setting, so that somebody says it at every start.
`-effort` of `run` and `chat`, or `effort` of a model, sets the level of effort; a session keeps its level until the flag is given
again ([FX-179](FX-179.md)).

## What was built

In `cmd/fingers/`:

| Where | What |
| --- | --- |
| `main.go`, `config.go` | The commands, the exit codes, the settings. The process ends in `main` and nowhere else |
| `host.go` | `Host` of `rpc`, made of the parts below |
| `session.go` | `Session` of `rpc`, also behind `run` and `chat`: the queue, one job of the engine for each message, and the events of the engine as entries and events of the session |
| `job.go` | One engine copy with one run, in memory. `play` returns when the record of the run is packed and nothing of it runs any more |
| `earlier.go` | Puts the conversation before a message in front of the job that answers it |
| `gateway.go` | The two memory tools, and calls that a person changed |
| `path.go` | The way to the models: credentials, network list, thinking level, use |
| `messages.go`, `sessionfile.go`, `files.go` | Entries of a session, the file of a running session, `session show` and `session export` |
| `terminal.go` | What a person sees, and the question before a tool call |
| `instructions.go` | `AGENTS.md` and `SKILL.md` as texts |

Elsewhere:

- `conformance/texts/tools/memory/`: 21 texts of the old code, the words around the memory and the texts of the two memory tools.
- `local.Connection.Authorize` and `local.NewModelStepperOver`: credentials that never enter the environment, and a transport of the
  caller.
- `local`: a tool host leads a session of its own. On Linux its commands end with it, also when it was killed (GR691).
- `rpc.About.Servers`: `hello` announces `mcp` only when the program can call the tools of servers, and `rpc` refuses
  `mcp_servers` otherwise ([FX-75](FX-75.md)). `rpc.WithoutForeignMemory` is
  exported. The reason is in [proposal-FX-31b-1](../notes/proposal-FX-31b-1.md).
- `engine/compact/control`: a cut inside the turn 0 takes all of it. Turn 0 is what was said before the job. Before, a conversation
  that was carried on could not be made shorter, because the cut has to fall between two turns.

## Rules

- **A key is never in the arguments, in a settings file, in a log or in a session file.** `run` and `chat` read it from the
  environment. When a command finds it there, it is taken out of the result before the model, an event or the session file has it. In
  the managed mode the credentials come in a command and stay in memory; no key of the environment is used.
- **A tool call that does more than read in the working folder waits for a yes**, typed after the question was shown. The question shows
  the whole call, and characters that steer a terminal or hide text as their numbers. Without a person in front of the program the call
  is refused. `-unattended` turns the questions off.
- **The model has only the tools that the caller named**, in the request and when it calls one.
- **A changed call runs with the changed arguments only.** It is repaired, checked against the schema and planned like a call of the
  model (`toolcall.PlanCall`), and what fails there does not run. A call counts as changed only when the answer to the question differs
  from what was asked; one that nobody changed runs as the engine planned it.
- **A yes counts only for arguments that every reader understands in one way.** When a person was asked and the arguments have no
  canonical form, for example because a member is there twice, the call does not run and the model reads why. A call that nobody was
  asked about still runs with what the engine repaired.
- **A model gets the memory that was accepted for this message, and no other.** A session file can be a checkpoint of a managed run, so
  the command line takes the memory of that run out of it.
- **An item of the memory is one line** of the result, so none can look like further items, and an answer ends after 20,000 characters.
- **`AGENTS.md` and `SKILL.md` are texts.** They are read from the root of the repository down to the working folder, through an
  `os.Root`, so a link that leads out is an error. Nothing in them runs. The managed mode reads neither.
- **No request goes to a host outside `configure.network`**, and none after a limit.

## Decisions

- **One job of the engine for each message.** A run of the engine has one order. So a change of the tools or of the prompt gives a new
  prefix by itself (GR650, GR674).
- **Every call of an earlier job counts as one that changed something**, because nobody knows any more whether it did.
- **No client for tool servers.** `rpc` refuses `configure` with `mcp_servers` with the code `unsupported`, and `hello` does not announce
  them.
- **`compact` on request is refused** with the code `unsupported`: the control of the engine makes a compaction only inside a run.
- **A message for the active run takes no pictures**, because the engine steers with text.
- **`session export` writes a session file and no HTML page.**
- The checkpoint `fingers.session.v1` (GR666) is a session file, and `rpc/checkpoint.go` defines it.

## How it is tested

Unit tests without a network, a process or a model, in bubbles of `testing/synctest`. The engine, the compaction, the model path with
the real encoder and reader, and the session are the real ones; the tests give the network and the owner of the tools.

- `replay_test.go`: the seven transcripts of `conformance/rpc/` through `rpc.Serve` with the `Host` of this program, compared by the
  rules of `conformance/rpc/README.md`. The credential goes to the provider and is in no record, log line, body or file.
- `talk_test.go`: the event order, and the arguments that the owner of a tool gets, for 22 of the 101 scenarios of `conformance/loop`
  through `run -json` (below); the key; the packed record; the notes of the token saver; a session that is carried on;
  compaction of a carried conversation, twice; the memory; approvals; the question; `chat`; a stop.
- `settings_test.go`: settings, exit codes, the network list, session files, instructions.
- `local/commands_linux_test.go` ends the commands of a killed host with real processes of the system's shell.

### The scenarios of the loop corpus

`TestEventOrder` plays every scenario that one task of `run` can express, and `notOneTask` in the test says for each other one why it
is left out: it needs another input than one prompt, hooks, a listener that holds or fails the run, a transcript or a thinking level
from before, a setting that `run` does not have, or a prompt of several messages (`system-message-in-prompt-003`). The tests of `engine`
play those.

Three things are not compared: updates of a message or a call, because the owner of the tools in this test sends none; `provider_event`,
which is no event of a session; and `auto_retry_*`, which the corpus does not have (DV-12).

### The red side

| Rule | Test | Seen failing in |
| --- | --- | --- |
| The events of a session come in the order of the protocol, and a message for the active run is answered once | `TestReplay/managed-run` | 51717706267: the prompt came up as a notice, and the steering message ran a second time |
| The end of a call that the engine refused comes before the message with its result | `TestEventOrder/cut-answer-runs-no-tool-008` | 51719950138 |
| After a limit no further turn begins, and the caller hears of the limit once | `TestReplay/limit-max-cost` | 51719950138 |
| A model that fails three times fails the turn that it was asked in | `TestReplay/model-error` | 51719950138 |
| An approval is told once, by its own events | `TestReplay/approval`, `/approval-rules` | 51719950138 |
| The model has only the tools that the caller named | `TestMemory/tools` | 51719950138: `bash` was shown although only `read` was named |
| A tool that the caller did not name does not run when the model calls it all the same | `TestNamedTools` | 51721061826: `bash` ran |
| The commands of a killed tool host end with it | `TestCommandsEndWithTheirHost` | 51719026566, taken out on purpose |
| `Authorize` takes the place of the key of the environment | `TestAuthorize` | 51719026566, taken out on purpose |
| A key goes out of the result of a tool before the model, an event or the session file has it | `TestKeyStaysInside/run` | 51727821186, broken on purpose |
| What goes into the session file has no key, also not in the error of a provider, and only the owner of the file reads it | `TestKeyStaysInside/failure`, `/run`, `TestSessionFile` | 51727821186, broken on purpose |
| Of two keys the longest goes first, so that no part of one stays | `TestHider` | 51727821186, broken on purpose |
| The memory of another run, of a session file and of an earlier message does not reach the model, and the accepted one does | `TestMemory/of_another_run`, `/in_a_session_file`, `/accepted` | 51727821186, broken on purpose |
| A result of the memory names its owner, and the system text has the two memory tools | `TestMemory/tools`, `/system_text` | 51727821186, broken on purpose |
| An item of the memory is one line, and an answer ends after 20,000 characters | `TestRecall` | 51727821186, broken on purpose |
| Without a person, after an empty line, for a tool that nobody knows and after a yes typed before the question, nothing runs. The question hides no character | `TestQuestion` | 51727821186, broken on purpose |
| A refused call does not run, and a changed one runs as it was changed | `TestDecisions/refused`, `/changed`, `TestReplay/approval`, `/approval-rules` | 51727821186, broken on purpose |
| An unchanged call runs as the engine planned it, and a changed one is repaired and checked first | `TestArguments`, four cases | 51727821186, broken on purpose |
| A yes to arguments without a canonical form runs nothing | `TestArguments/a_yes_to_a_member_that_is_there_twice`, `/the_same_with_a_space` | 51730783172, before the fix: `rm -r build` ran |
| No request goes to a host outside `configure.network`, and `*.` stands for a whole label | `TestNetworkList`, `TestAllowed` | 51727821186, broken on purpose |
| A link out of the repository is not followed | `TestInstructions` | 51727821186, broken on purpose |
| A cut inside turn 0 takes all of it, so a carried conversation can be made shorter | `TestCutInTurnZero` in `engine/compact/control`, `TestCompaction` | 51727821186, broken on purpose |
| A flag wins, an unknown member and a key in the place of its name are errors, and wrong settings end with 2 | `TestSettings`, `TestExitCodes` | 51727821186, broken on purpose |
| The process ends in `main.go` only, and an error is printed without control characters | `TestSources`, `TestErrorsAreClean` | 51727821186, broken on purpose |
| A record that cannot be written is an error of the run | `TestRecordIsPacked/not_packed` | 51727821186, broken on purpose |
| The notes of the token saver name a file from the workspace | `TestSaverShortensPaths` | 51727821186, broken on purpose |
| The use of a summary is counted | `TestUsageOfASummary`; the tests of [FX-75](FX-75.md) took its place | 51727821186, broken on purpose |

Run 51719026566 broke rules of `cmd/fingers` too, but the package did not compile, so it says nothing about them; run 51727821186 took
its place. In that run `TestRecordIsPacked/packed` stayed green although `play` no longer waited for the record: the test looks after
all tasks of the bubble have come to rest. The case `not_packed` holds that rule, because only a `play` that waits can return the error.

**Not seen failing:** `TestCarryOn`, `TestChat`, `TestCancel`, `TestSessionCommands`, `TestFrontMatter`, `TestProtocolVersion` and
`TestRefusedConfigurations`. No rule that they protect was broken on purpose.

The bubbles of the tests have a runtime of their own. The steady clock of `core.NewRuntime` is that of the machine, which a bubble does not
replace, so in the first run the engine slept on one clock and measured on the other.

## Not covered

- **No run against a real provider and no run with the real tool host** is part of the tests.
- **One program at a time writes a session file.** There is no lock.
- **On macOS the commands of a tool host that was killed go on**, and everywhere a command that began a session of its own.
- **`session.CarryObjects`** ([FX-31c](FX-31c.md)) is not called: a job gets the conversation before it as blocks in memory and not as
  bodies of its journal, so no line of it has to fit into an entry.
- The differences from the old code are [DV-73](../../conformance/DEVIATIONS.md#dv-73).
- **Sub-agents in the process** (DV-14) and the browser: neither is there, and `hello` does not announce them.
