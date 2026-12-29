# The failure model

**Status: built: the simulator kernel (`sim/kernel`), the scenarios of the whole engine (`sim/scenarios`) with their checkers
(`sim/checkers`), the turn loop (`engine`), the takeover of runs (`engine/recovery`) and the engine's side of the sandbox
(`engine/sandbox`).** The table says what the engine must do, and [the scenarios](#the-scenarios) try it over 2,000 seeds
each. Decisions: FG25, FG29 to FG31, FG33, FG57 to FG59, RC74, RC113, AD21.

| Failure | What happens | Lost |
| --- | --- | --- |
| A copy dies while the model answers | The next holder reads the journal and asks again | Part of an answer |
| A copy dies during a tool | A reading call runs again. For a changing call the owner is asked: its result is used, or the call runs under its key. Unknown and not repeatable: a person is asked | Nothing |
| A run kills its copy again and again | Its takeovers and the readings of its journal are counted, it is taken up alone, and after five it parks; a person is asked. A journal that is read no more is dropped unread after the history days | The packed conversation of a run whose journal kills its reader |
| A copy freezes and wakes late | Its writes change nothing, because the epoch has moved on | Nothing |
| A copy is updated | It gives its shards away at the end of a turn | Nothing |
| The provider's stream breaks | The answer is thrown away and asked again, then on the next model of the run's list; then the run parks | Part of an answer |
| The account at the provider is used up, its credential is refused, or it does not know the model | The run parks and the note says what a person has to put right. No other model is asked | Nothing |
| A sandbox dies | A new one starts from the last saved files. The model is told, and a command that was running is not run again | Files changed since then |
| A sandbox dies, and then the copy | What became of each command that may not run twice stands in its row before the run gets another sandbox. So the next holder does not send it again ([sandbox.md](sandbox.md)) | As when the sandbox dies |
| Memory is late | The run goes on without it, and the model is told | Nothing |
| The limits cannot be asked | Running work goes on for a while, then parks | Nothing |
| The journal cannot be written | A run stops before its next change | Nothing |
| The journal is lost | A new attempt starts from the order and finds the changes that were already made | The run's thinking, not its changes |
| Entries of a journal are lost or damaged | The run does not go on. After its end, what can be read becomes its record, the entries that cannot be read are kept beside it byte for byte, and there is an alarm ([journal.md](journal.md)) | What the lost entries said |
| The work grew above the approved size | The running call ends, nothing new starts, the run parks and its order is not released until a person has answered | Nothing |
| Emergency stop of an agent, a job definition or a provider, or a right that was taken away | No further call of a tool and no further try of a model step begins, also inside a turn. What runs goes to its end, its results are written, and the run parks. The calls that did not start stay open and are asked again when the run goes on | Nothing |

Four invariants follow, and every schedule of the simulator must keep them:

1. One accepted chain of journal entries per run ([journal.md](journal.md)).
2. No change under an old epoch ([ownership.md](ownership.md)).
3. Every changing call with a key happens at most once ([tools-and-changes.md](tools-and-changes.md)).
4. The intervals of a run add up to the time it held its place ([limits-and-clock.md](limits-and-clock.md)).

`checkers.Installation.Check` checks them after every schedule of [the scenarios](#the-scenarios), and `sound` in
`engine/recovery/rules_test.go` after those of the package `engine/recovery`.

## The scenarios

`sim/scenarios` puts together an installation of copies with the real engine, life cycle, recovery, shard keeper and sandbox
sessions, on the run store and the journal in memory and the fake host. Each scenario causes one kind of failure at a place
that the seed decides.

| Scenario | What happens | Gate |
| --- | --- | --- |
| `kill` | A copy dies at any point of any step of a turn; in about one seed in nine the next one dies too, while it takes over (planned in a third, but many takeovers never pass the point that was drawn) | GT9 |
| `freeze` | A copy stands still around a change, for 10 to 32 s, and wakes up when another one has its shards | GT10 |
| `sleep` | The machine of a copy sleeps, for 30 s to 5 min | GT10 |
| `journal-lost` | The journal is lost after a payment, or after something was created. The next attempt asks for the same, for another amount, or for another target. A person is asked before anybody is paid again, the same target or another one, unless the tool says that it moves no money: then only the same target asks. In about one seed in five the payment is made by a sub-job, and the second attempt places that sub-job anew with other words | GT11, FG58 |
| `primary` | The run store changes its place around the death of a copy | GT8 |
| `leases` | Clocks run up to 5% wrong, and renewals of the lease are late | GT8 |
| `close-storm` | Every write that settles, parks or closes arrives three times, and a copy dies around the end of a run | GT19 |
| `stop` | People stop runs under load. Two seconds later the model step of such a run is over, and no step, no tool call and no change of it begins, also while a copy gives the shard away | GT6 |
| `stop-order` | Requests to close orders come at any time, also between two attempts of jobs that fail. No attempt begins after a request, and the order ends as done, as not finished or as cancelled | FG42 |
| `not-begun` | A copy holds runs that it has not begun. Some are stopped and ended, some are paused first, and one of those is begun before it is ended. None of the time before a begin is charged. The copy is written in the scenario and is not an engine, because an engine begins a placed run at once | FG42 |
| `taken-away` | Runs lose their right, or an emergency stop comes for all of them, under load. From that moment no call and no model step of such a run begins, it parks with the right reason, and no change is left of which nobody knows the end | AD21, RC93 |
| `kept` | A second copy joins while the first one is in calls that end about 60 s later. Each shard that is given away is released or kept, exactly one of the two; no call is lost, and what came for a shard that is kept begins within 3 s | FG29 |
| `sandbox-hold` | A run does not need its sandbox for so long that it is given back, and needs it again | FG38 |
| `sandbox-save` | A copy dies between a save and the row that names it, and the sandbox may be lost too | FG39 |
| `external` | A copy and the worker of an external loop die: before the entry of the start, between the entry and the start, after the start, or when a change was made that no batch has | FG58 |
| `compaction` | A long job fills a small context window, and the summary says nothing. Every request behind it has all facts of the job | GT14 |
| `shards` | Two of five copies die, one after the other or nearly together | GT12 |

When the time of a World is over, `sim/checkers` looks at what is left: at the journal, the rows, the claims of the shards, the
saves and what the outside owner of the changes knows. It never asks a copy. The rules:

- There is one accepted chain of entries. Each epoch in it was opened by a copy that held the shard, and the row of a finished
  run names its last entry.
- No change was planned under an epoch after the next copy took the shard.
- Every key changed something once at most, the rows say what the owner knows, and nothing of an old holder happens after the
  next one has gone on.
- An order is done exactly when one attempt finished, and it has a proof.
- The stretches of held time do not overlap. One that a death ended ends at the last sign of life. Their sum is what the order
  is told.
- A sandbox starts from the last save that the broker acknowledged, or from a later one whose answer was lost.

A scenario also counts what its seeds led to, and its test fails when a case is not reached. `TestEveryScenarioFindsAFault`
plants a fault under each of them, such as a run store without its fence, and fails when fewer than 5 of 200 seeds find it. Where
the fault can show only when the event of the scenario happens, `TestThePlantedFaultsNeedTheirEvent` shows that it breaks nothing in a
run without the event. A build with the tag `brokenfence` has no fence at all:

```sh
go test ./sim/scenarios                      # 2,000 seeds of each
go test -short ./sim/scenarios               # 200 seeds of each
go test -tags brokenfence ./sim/scenarios    # must fail
```

## The simulator

The simulator runs the real engine code, not a model of it. The engine takes time and concurrency only from
`core.Runtime` ([CONTRIBUTING.md](../../CONTRIBUTING.md), rule 6); `sim/kernel` is a second implementation of that
interface in which nothing happens by chance:

- **One task at a time.** Every function started with `Go` or `After` is a task. Exactly one task runs; the others
  stand still. There is no parallel execution inside a `World`, so simulated code needs no lock against other tasks.
- **Steps.** A task runs until it reaches a *scheduling point*, and that stretch is one step. The scheduling points
  are `Sleep` (also with zero), `Queue.Take` with a timeout other than zero (also when a value waits), `Point` and
  `PointErr`. Nothing else gives the processor away: `Go`, `After`, `Put`, `Take(0)`, `Len`, `Now` and `Steady` are
  part of the step they are called in. What a task does between two scheduling points cannot be interrupted, cut in
  half by a kill, or seen half-done by another task.
- **The next task comes from the seed.** After each step the kernel picks the next task among those that may run,
  each with the same chance, from a random generator seeded with the `World`'s seed.
- **Time is virtual.** *True time* starts at zero and moves only when no task may run; it then jumps to the next
  event (a timer, the end of a freeze, the end of a delay). A step takes no time. Events that fall on the same moment
  make their tasks ready together, and the seed decides their order.
- **Groups.** `World.Runtime(group)` gives the runtime of a group, which stands for one process, for example one
  engine copy. A task belongs to the group whose runtime started it. A group has a *steady clock* of its own: it
  starts at zero, runs at the group's skew, and keeps counting while the group is frozen. `Sleep`, `After` and the
  timeout of `Take` are measured on the steady clock of the group. The wall clock (`Now`) is the same for all groups:
  2026-01-01 00:00:00 UTC plus true time; it is for display.
- **Random bytes** (`core.EntropyOf`) follow from the seed and the group's name, so ids repeat from run to run and do
  not depend on what other groups do.
- **Queues** are first in, first out. Takers are served in the order they came; a `Put` hands its value straight to
  the first waiting taker.

The same seed gives the same schedule: the same tasks, in the same order, at the same times. Three things break
that, and none of them is allowed in code under simulation: a goroutine, a channel or a clock of its own (the lint
job rejects them), a choice that depends on the order of a Go map, and a random number that does not come from
`World.Rand` or `core.EntropyOf`.

### Faults

| Fault | How to cause it | What it does |
| --- | --- | --- |
| Kill | `World.Kill(group)`, or `KillHere()` at a point | No task of the group runs another step. Its timers never fire; a value is never handed to its takers; what was put into a queue stays there. Deferred functions of its tasks do not run while the run goes on: a dead process cleans up nothing |
| Freeze | `World.Freeze(group, d)`, or `FreezeHere(d)` at a point | The tasks of the group do not run for `d` of true time. The steady clock keeps counting, so a task that wakes sees that the time has passed. Timers that come due make their tasks ready, and those run when the freeze ends. A second freeze extends the first |
| Skew | `World.Skew(group, ppm)` | The steady clock of the group runs fast or slow from now on, in parts per million, between `kernel.MinSkew` and `kernel.MaxSkew`. Waits under way end by the new rate |
| Delay | `Delay(d)` at a point | The task is held at the point for `d` of true time. The other tasks of its group go on |
| Fail | `Fail()` at a point | `PointErr` returns `kernel.ErrInjected` there. A point reached through `Point` cannot fail; a `Fail` fault on it ends the run as a failure of kind `fault`, so that a fault never passes without effect |

A fault at a point is set with `World.OnPoint(group, point, fault)`. It happens every time a task of the group
reaches the point, or only the n-th time with `.OnlyNth(n)`, counted from 1 per group and point. Several faults may
be set on one point; at each visit the first that applies happens.

A point is a place the code names: `rt.Point("journal.write-1")`. A place that can fail, such as a write to a store,
asks whether it does:

```go
if err := kernel.PointErr(rt, "store.write"); err != nil { return err }
```

Code that must not import `sim/kernel` calls `core.PointErr`.

Faults that happen at a time and not at a place are caused by a task of a group that stands for the outside world:

```go
w.Runtime("faults").After(40*time.Second, func() { w.Kill("copy-a") })
```

### Invariants

`World.Check(name, func() error)` adds an invariant. Every invariant runs after every step and after every move of
the clock, also after the last move, to the end of the run, in the order they were added; the first error ends the
run. An invariant reads state and changes nothing. It may read the clocks (`World.Now` for true time, a runtime's
`Steady`) and `World.Killed`.

A run fails in four ways, and the `Kind` of the `Failure` names which:

| Kind | Cause |
| --- | --- |
| `invariant` | An invariant returned an error |
| `panic` | A task panicked |
| `livelock` | More steps than the step limit (`World.StepLimit`, default `kernel.DefaultStepLimit`) ran without true time moving: some task never waits |
| `fault` | A `Fail` fault was set on a point that cannot fail |

### The trace

Every step and every fault adds one line. A `World` keeps the last lines (`World.KeepTrace`, default
`kernel.DefaultTrace`; a negative number keeps all). A line is fields separated by one space, without a space at the
end:

```text
<steps> <true time> <group>/<task>#<task number> start
<steps> <true time> <group>/<task>#<task number> sleep
<steps> <true time> <group>/<task>#<task number> take
<steps> <true time> <group>/<task>#<task number> point <point>
<steps> <true time> <group>/<task>#<task number> delay <duration> at <point>
<steps> <true time> <group>/<task>#<task number> fail at <point>
<steps> <true time> <group> skew <parts per million>
<steps> <true time> <group> freeze <duration>[ at <point>]
<steps> <true time> <group> kill[ at <point>]
```

- `<steps>` is the number of steps started so far, in decimal. The first step is 1; a fault set before the run has 0.
- `<true time>` and `<duration>` are written as Go writes a `time.Duration`: `0s`, `1.5s`, `2m0s`.
- `<task number>` counts the tasks of the `World` from 0 in the order they were started.
- The first four lines each stand for one step: the named task runs, coming from the scheduling point named (`start`
  the first time). `point` names the point the task gave the processor away at.
- `delay` and `fail` are written when the fault happens, inside the step that reached the point. `freeze` and `kill`
  have ` at <point>` when a fault at a point caused them.

`World.Fingerprint` is one 64-bit number over all lines so far, also over those no longer kept. Two runs with the
same fingerprint ran the same schedule.

A failure is written as:

```text
kernel: <kind>[ "<name>"] at step <steps>, time <true time>, seed <seed>: <error>
replay: fingers-sim -scenario <scenario> -seed <seed>
trace, last <n> lines:
  <line>
  ...
```

`<name>` is the invariant, or `<group>/<task>` for a panic and a fault. The line `replay:` is there when the `World`
was run from a `Scenario`. The stack of a panic is in `Failure.Stack` and is not part of this text, because it
differs from build to build.

### Exploring and replaying

A `Scenario` has a name, a function `Build(w *World)` that sets up a fresh `World`, and the true time `Until` it
runs to. `kernel.Explore(scenario, seeds, workers)` runs it once per seed, on several processors, and returns a
`Report`: how many seeds failed, and the first `kernel.MaxKept` failures in the order of the seeds. The report does
not depend on the number of workers. `kernel.Replay(scenario, seed)` runs one seed again and returns the same failure,
line for line.

`kernel.Main` is the command `fingers-sim` as a function. A main package hands it its arguments and the scenarios it
knows:

```text
fingers-sim -list
fingers-sim -scenario <name> [-seeds 2000] [-first 1] [-workers 0]
fingers-sim -scenario <name> -seed <n> [-trace 200]
```

The first form prints the names. The second explores `-seeds` seeds from `-first` on and prints one summary line,
`scenario <name>: <n> seeds, <n> failed, <n> steps, <real time>`, then each kept failure. The third replays one seed
and prints its failure, or `scenario <name> seed <n>: ok, <n> steps`. It ends with 0 when every seed held, 1 when one
failed, 2 when the arguments were wrong.

The command is `cmd/fingers-sim`. It knows the scenario `ToyLease`, right and with its planted bug, and the scenarios of the whole
engine, `scenarios.All()`. So the replay line of a failure in CI works as it is printed. A seed of any other scenario, one that
stands in a test, is replayed from a test with `kernel.Replay`, or with `kernel.Main` and the same arguments.

## How to write a scenario

The reference is `kernel.ToyLease` in `sim/kernel/toy.go`: two copies renew one lease at a store, and the invariant
is that never both hold it by their own clocks. With its bug planted, a copy counts its lease from the answer of a
renewal and not from its start; the kernel finds that within a thousand seeds, when a copy is frozen for long between
the answer and its use.

1. **Give every process a group.** `rt := w.Runtime("copy-a")` and hand `rt` to the code as its `core.Runtime`. Stores
   and other shared things that stand for a separate machine get a group of their own, so that their clock is not a
   copy's clock.
2. **Start the code with `rt.Go`.** Build runs before the first step; nothing has run when it returns.
3. **Take every random choice from `w.Rand()`**: which copy to hurt, when, for how long, how slow the network is. It
   is seeded from the `World`'s seed and is apart from the generator that orders the tasks, so one more draw in a
   scenario does not reorder its tasks.
4. **Set the faults.** `w.OnPoint` for faults at a named place, a task of an outside group for faults at a time,
   `w.Skew` for clocks.
5. **Name the points in the code under test** where a kill, a freeze or a delay can matter: before and after every
   write to a store, and between a check and the action that relies on it. Without a point, the kernel cannot stop a
   task between two lines. Each point is also a place where another task may run, so points widen what the kernel
   explores.
6. **Add the invariants with `w.Check`.** Write each so that it holds at every moment, not only at the end: it runs
   after every step. An invariant on what a copy believes reads the copy's own clock; that is how "a frozen copy
   knows its lease is over" becomes checkable.
7. **Choose `Until`** so that the fault and the recovery fit, in true time. The longest is 2^56 ns, more than two
   years; a longer one is cut to that.

```go
func Example() kernel.Scenario {
	return kernel.Scenario{Name: "example", Until: time.Minute, Build: func(w *kernel.World) {
		store := newStore(w.Runtime("store"))
		a := newCopy("copy-a", w.Runtime("copy-a"), store)
		b := newCopy("copy-b", w.Runtime("copy-b"), store)
		w.Runtime("copy-a").Go("lease", a.loop)
		w.Runtime("copy-b").Go("lease", b.loop)
		w.Skew("copy-a", w.Rand().IntN(200_001)-100_000)
		w.OnPoint("copy-a", "renew.answer", kernel.FreezeHere(12*time.Second).OnlyNth(1+w.Rand().IntN(10)))
		w.Check("one holder", func() error {
			if a.holds() && b.holds() {
				return errors.New("both copies hold the lease")
			}
			return nil
		})
	}}
}
```

A test then explores it and prints the first failure, which carries its replay command:

```go
if r := kernel.Explore(Example(), kernel.Seeds(1, 2000), 0); !r.OK() {
	t.Fatalf("%s\n%v", r, r.Failures[0])
}
```

### Pitfalls

- **A hidden goroutine, a real timer, or a channel** in simulated code runs outside the schedule and breaks replay.
  The lint job rejects them in the packages under simulation; code those packages call must follow the rule too.
- **The order of a Go map** differs from run to run. Sort the keys before a choice depends on them.
- **Random numbers** come from `w.Rand()` in a scenario and from `core.EntropyOf(rt)` in the engine, never from
  `math/rand`'s global generator or `crypto/rand`.
- **A lock held across a scheduling point** stops the whole simulator when a second task wants it: the tasks run on
  one thread of control. Simulated code gives a lock back before it calls `Sleep`, `Take`, `Point` or `PointErr`.
- **A task that never reaches a scheduling point** hangs the run; one that reaches them without ever waiting ends it
  as a `livelock`.
- **A `World` runs once.** `Run` ends every task that is still in the middle of its function by unwinding it, and
  then deferred functions run. Runtime calls made by those deferred functions do nothing. Code that recovers every
  panic must still end: after a few tries the kernel ends such a task for good.
- **Tasks must not end their goroutine themselves** (`runtime.Goexit`, `t.FailNow`, `t.Fatal`): report through an
  invariant or a panic.
- **Use the runtime of the task's own group.** Its clock, its faults and its points are found by the runtime value
  that is called, its kill and freeze by the group that started the task.
- **A steady clock is one process's own.** Two groups' steady clocks are never compared; only a store's clock
  decides who holds a lease.

## What the kernel does not do yet

- It picks the next task evenly at random. It does not steer towards rare orders, and it does not enumerate all
  orders of a small scenario.
- It has no model of a network or a store: a scenario builds those from tasks, queues, `Sleep` and points.
- A failing seed is not made smaller: the trace is as long as the run.
