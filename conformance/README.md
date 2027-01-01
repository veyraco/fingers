# Conformance

Two kinds of things live here:

- **Recorded files**: what the old code did, or what a protocol says, against which the new code is tested. Each folder has a
  page of its own; [FORMAT.md](FORMAT.md) describes `loop/`, and [DEVIATIONS.md](DEVIATIONS.md) lists the intended differences.
- **Kits** (`kits/`): tests that **another program** runs against its own code, to prove that it keeps a contract of the
  engine.

## The kits

| Kit | Package | Proves | Contract |
| --- | --- | --- | --- |
| Tool owner | `conformance/kits/owner` | A program that makes changes for the engine makes each at most once | [tools-and-changes.md](../docs/architecture/tools-and-changes.md), "What the owner of a tool must do" |
| Sandbox broker | `conformance/kits/sandbox` | A broker gives each run a sandbox of its own, and a command outlives the engine copy that asked for it | [sandbox.md](../docs/architecture/sandbox.md), "What the broker must do" |
| Source of definitions | `conformance/kits/definitions` | A host's definitions say when they are away or unreadable, and never answer with another text | [turn.md](../docs/architecture/turn.md), "What the source of the definitions must do" |
| Worker of the external loop | `conformance/kits/external` | A worker that runs the loop of a vendor's SDK loses no call and no batch, and never runs two loops of a run | [external-loop.md](../docs/architecture/external-loop.md), "What the worker has to keep" |

A kit imports `core`, `dialect`, `gen` and `port` of this module and nothing of the engine or the fakes.

Get the module at a commit, as a test dependency (there is no release yet, see "Versions" in
[CONTRIBUTING.md](../CONTRIBUTING.md); keep `github.com/veyraco/fingers` in `GOPRIVATE`, so that no public proxy is asked).

Every kit has a `Subject`, which you fill, and `Run`, which returns a `kits.Report`:

```go
report := owner.Run(t.Context(), subject)
t.Log(report) // also says what was skipped, and why
if !report.OK() {
	t.Fail()
}
```

A finding names the rule by its number in the contract, the case, and what was wrong. A case that does not apply to the
subject is skipped and never counts as passed.

### Tool owner

Until an owner passes, its tools are declared as "must not be repeated".

```go
subject := owner.Subject{
	Runtime: clock,                // see below
	Client:  client{service},      // Execute and CloseKey, as the tool gateway calls them
	Org:     org,                  // an organization that the service knows
	Other:   other,                // a second one, or nothing for a service of one organization
	Inside: owner.Tool{
		Name:      "records__set",
		Arguments: func(target string) []byte { return fmt.Appendf(nil, `{"id":%q}`, target) },
	},
	Failing: &owner.Tool{          // calls that reach the service and fail there, or nil
		Name:      "records__rename",
		Arguments: func(target string) []byte { return fmt.Appendf(nil, `{"id":"no-such-record","name":%q}`, target) },
	},
	Outside: nil,                  // or a tool that calls an outside system, with a switch that silences it
	Window:  10 * time.Minute,     // how long the service remembers a key, or owner.Forever
	Changes: func(tool, target string) (int, error) { return countRows(target) },
}
```

- **The client** gets the key in its binary form (43 bytes), the digest, the epoch and the canonical arguments. It sends them
  the way the gateway does and turns the answer into a `port.ToolResult`. It returns an error only when no answer came.
- **`Other` is a second organization** that the service knows. The kit plays the same run, epoch, turn and call for both and
  expects two changes: the organization is the part of the key that keeps them apart. Without `Other` this case is skipped,
  and the report says so.
- **`Failing` is a tool whose every call fails** and changes nothing. A repeat must get the same failure as `ToolError`,
  never as `ToolReplayed`. Without it the case is skipped.
- **A target** is at most 64 bytes long and holds only lower-case letters, digits and hyphens.
- **`Changes` counts what really happened**: rows, or messages that arrived at the outside system. An owner that is asked
  whether it kept its word always says yes.
- **The clock.** The kit waits about three windows. Give the service a clock that a test can move, and the kit a runtime that
  moves it:

```go
type jumping struct {
	core.Runtime               // core.NewRuntime()
	ahead *atomic.Int64
}

func (j jumping) Steady() time.Duration { return j.Runtime.Steady() + time.Duration(j.ahead.Load()) }
func (j jumping) Now() time.Time        { return j.Runtime.Now().Add(time.Duration(j.ahead.Load())) }
func (j jumping) Sleep(d time.Duration) { j.ahead.Add(int64(d)) } // moves the service's clock too
```

  With this clock the case "closing while the change is made" sends its closes at nearly the same moment instead of spreading
  them. A runtime of the simulator (`sim/kernel`) spreads them.

**A race can hide.** The kit lets several callers make one call at the same moment, in eight rounds with a new key each. That
finds a race often, not always: a pass is no proof that there is none.

**What the kit cannot see:** whether the key and the change are written in one transaction, and whether a key outlives a
restart of the service. Test both in your own code, by stopping the service between two steps.

### Sandbox broker

```go
subject := sandbox.Subject{
	Runtime: core.NewRuntime(),
	Connect: func() port.SandboxBroker { return newClient() }, // each call stands for another engine copy
	Run:     func() (port.RunContext, error) { return placeRun() },
}
```

The kit runs `write`, `read` and `bash` of [PROTOCOL.md](../tools/PROTOCOL.md) in the sandboxes. `bash` gets `echo` and `sleep`
only. On a real clock the kit takes about ten seconds and the time to start fourteen sandboxes.

**What the kit cannot see:** that the sandbox opens the only connection and that nothing can connect to it (rule 2). Prove that
where the network is set up. **What it does not cover yet:** what is in saved files (rule 4; the kit sees only that the next
sandbox starts from them), the flags of a run, a sandbox that nobody asks for (rule 7), and what happens to a command when its
sandbox is lost.

### Worker of the external loop

The kit plays the engine that starts the loops, and the model that the SDK asks. So your test needs no engine and no provider: it
points the SDK at a small model endpoint of its own, which passes each question to the kit.

```go
subject := external.Subject{
	Runtime: clock, // see below
	Connect: func(e external.Engine, m external.Model) (port.ExternalLoop, error) {
		return startWorker(e, m) // requests go to e, questions to the model go to m
	},
	Run:       func() (port.RunContext, error) { return newRun(), nil },
	Conn:      port.ConnectionRef{Connection: connection, Model: "the-model"},
	GiveUp:    0,                    // 15 minutes, or what the worker was built with for this test
	LoseBatch: worker.LoseNext,      // or nil
	Restart:   worker.CrashAndStart, // or nil
}
```

- **`Engine` has the three requests of a worker** as messages of `engine.proto`. Turn its errors into what your client of the engine
  gives you: `port.ErrOldStart` ends the loop; `external.ErrNoLoop`, `external.ErrLost` and every other error are no answers. The
  requests have to arrive in the order in which they were sent, and when the worker gives a request up, its context has to end.
- **`Model.Answer` is called once for each turn of a loop.** `Ask` has the start of the loop, the tools that the SDK offers the model,
  and everything that the model is shown; the body of the SDK's request will do for that. Take the tools from the request too, not
  from what the loop was started with, or rule 8 is not tested. A side question of the SDK, for example for a title, is answered by
  your endpoint.
- **The model is a script.** It makes calls to `records_look` and `records_set`, and its texts and the results hold words by which the kit
  sees what a later loop still knows. It never reads an entry of a session.
- **`LoseBatch` and `Restart`** play a failure inside the worker. Without them the cases are skipped, and the report says so.
- **The clock.** With 15 minutes the kit takes more than an hour, and a clock whose `Sleep` jumps does not work here, because the
  worker waits too. Either run the kit and the worker in a bubble of `testing/synctest`, on a runtime that uses package `time`
  (`bubble` in [external_test.go](kits/external/external_test.go)), or build the worker with a shorter `GiveUp`: with 30 seconds, the
  least that the kit takes (`external.LeastGiveUp`), it needs about six minutes. The report then says that the 15 minutes were not
  looked at.

**What the kit cannot see:** whether an entry of the session holds what the worker says, as long as the model is not shown it; whether
the answer of `Running` is true for a machine that the kit did not cut off; and what the SDK does without the model and the engine, for
example a tool that runs on its own.
