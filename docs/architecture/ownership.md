# Ownership and takeover

**Status: the rules, the store in memory, the lease loop, the engine behind it and the takeover of a run are built.**
`runstate/rules.go` holds the rules, `runstate/mem` a store in memory that follows them, `runstate/api.go` the interface,
`shard` the lease loop, `engine/recovery` the takeover. A platform brings its own store on a transactional database, and
holds it to the same promises with the cases of `runstate/storetest`; its package comment says how.
Decisions: FG11, FG15, FG28 to FG30, FG33, FG41, FG42, FG45, FG48, FG50, FG55, FG58, FG59, FP5, RC5, RC8, RC23, RC80.

## Shards

Every run belongs to one run shard. The admission of a run computes it once, `core.ShardOf(run id, number of shards)`,
and stores it in the run's row. Everything later takes the shard from the row or from the call, never from the number:
a wake names it (`WakeRequest.run_shard`), an approval and a request of an external loop find the run that is here or
read its row, and the journal sweep reads the row. So a run keeps its shard when the number of shards grows. Nothing in
this repository grows it. An engine copy holds whole shards and is the only writer of their runs.

## Leases and epochs

A copy shows that it is alive by renewing its lease with the store's clock. When a lease is over, another copy may
claim the shards, and the claim raises the epoch of each. A copy measures its own lease on the steady clock, which
goes on while the machine sleeps, and stops its runs before the lease is over.

- The epoch of a shard only rises. It stays when the shard is given away, so the next holder gets a higher one.
- A copy whose own lease is over claims nothing: what it took could be taken from it at once.
- For a while after the store changed its place nobody claims anything (`runstate.PrimaryGrace`), because a renewal may
  have been lost with the old place. The grace is not shorter than a lease.
- A holder whose lease is over still holds its shards until somebody claims them. When it renews in time, it goes on
  under the same epoch.

## The fence

`core.Fence` names shard, copy and epoch. Every write to the run store carries it and changes nothing under an old
epoch ([CONTRIBUTING.md](../../CONTRIBUTING.md), fencing rule). The journal's fence is the epoch rule
([journal.md](journal.md)); a changing tool call is fenced by its row and its key
([tools-and-changes.md](tools-and-changes.md)).

The fence holds when the shard's holder is the copy and its epoch is the one named. A free shard is held by nobody, also
not by a fence without a copy. A fence for one shard covers no run of another. The fence does not ask whether the lease
is over: until somebody else has claimed the shard, no second writer exists.

The fence protects a run only when the store keeps every claim it has confirmed. A database that fails over to a copy
which lacks the last claim gives the same epoch twice. Keeping confirmed writes through a failover is the duty of
whoever runs the database.

## The proof of a lease

`shard.Keeper` holds the lease of one engine copy. Its numbers are in [limits-and-clock.md](limits-and-clock.md): the
pause between two renewals (`Renew`), the time a renewal counts (`StopAfter`), the length of the lease (`Lease`).

- **One statement per copy.** A copy sends one renewal every `Renew`, whatever the number of its shards and runs. Each
  goes out in a task of its own, so one that hangs does not hold up the next. After a pause the copy does not catch up.
- **A renewal counts from the moment before it was sent**, on the copy's steady clock, for `StopAfter`. How long the
  message was under way does not matter. Of several confirmed renewals the one sent last counts.
- **Only a confirmed renewal extends the proof.** Without one, `Keeper.Valid` is false `StopAfter` after the last. It
  reads the clock on every call, so it is right in the first step after a sleep. `Owner.Suspend` tells the engine too.
- **A lapse is seen on the store's clock.** When the store's time in an answer is not before the end of the lease that
  the last confirmed renewal gave, there may have been a time without a lease. Then nothing is proven: `Valid` stays
  false until the copy has read which shards the store gives to it. A shard that is no longer its own is lost; the
  others go on under their epochs.

`Fence` says whether the copy holds a shard, and `Valid` whether it may start something. An actor asks both before every
model call and every change.

The time limit is not what makes this safe. A copy that is stopped between the question and its write still writes late,
and the fence of the store and the closed keys of the owners are what refuse it. The limit keeps this rare: two copies
never believe at the same time that they hold a shard, as long as

> (1 + how much faster than true time the store's clock runs) / (1 - how much slower the copy's steady clock runs)
> is less than `Lease` / `StopAfter`.

With the default numbers that is 10/7: clocks may be wrong by 17% each, in the worst direction.

## Which shards a copy holds

After every confirmed renewal the copy makes one round at the store: it reads the leases, and it claims shards when it
may have more.

- **Share.** The shards are divided evenly, rounded up, between the copies that take new ones: those whose lease is not
  over, that are not leaving, that have fewer runs than planned and are not above the memory ceiling (FG48). Every copy
  works this out from the same leases. It is about load only; that a shard has one holder comes from the claim.
- **Claim.** A copy that takes new shards claims up to its share, free ones and those of dead copies. It also stops at
  the number of shards that would probably fill its plan of runs, judged by the shards it has, but always claims at
  least one. The store does not say how many runs a free shard has, so one round claims at most as many shards as the
  copy holds, and a few when it holds fewer. The first copy after a restart therefore learns from `Owner.Load` what its
  shards bring before it takes many. A copy without room claims nothing, and never drops what it has.
- **Speed.** When a lease of another copy ends before the next renewal, a round falls on that moment. So the shards of
  a dead copy are claimed right after its lease is over. While another copy's lease says that it is leaving, a copy
  with room makes a round every half second (`handOverPause`), so that a released shard does not wait for the next
  renewal. The target, under 1 s, is the time from the release of a shard to its next `Adopt`. How long a run waits for
  the longest turn of its shard before the release is another number, and is measured on its own.
- **Even out.** A copy above its share gives some away, a few at a time, in planned hand-overs. A copy that joins an
  installation gets its part in this way. The lease of the copy that gives does not say so. So a copy that takes new
  shards and has fewer than the share rounded **down** also makes a round every half second, for at most one lease
  length after the last claim that brought a shard, or after its first look at the leases when none did. Rounded down,
  because with 5 shards and 2 copies one of them has 2 for good; with an end, because the other copy may have a reason
  to keep its shards. A round that finds nothing free writes nothing. The even share, and at most 16 shards leaving at
  a time, are provisional, to be measured. A shard whose runs have not ended their turn after 60 s stays where it is, and is
  not chosen again for ten minutes (see [below](#a-hand-over-that-is-taken-back)).
- **A claim whose answer was lost** may have been carried out. The copy reads its shards with `ShardsOf` in every round
  until one lease length has passed, and adopts what it finds with its full grant: the same one the lost answer had.
  When the shard was taken from a dead copy, the round reads the leases too, because `Adopt` gets the lease of that
  copy. Without them the shard waits for the next round.
- **A claim whose answer came late** is adopted only while the lease is proven. After a lapse it counts only for the
  shards that the store still gives to this copy at that epoch.
- **An id is used by one process.** A fence cannot tell two processes with the same copy id apart. When a copy finds at
  its first look that it holds shards already, it gives them back and claims them again, so that the epoch rises.

## Giving a shard away

The order is fixed: the actors end their turn, the copy drops the fence, the store releases the shard. A release without
an answer is made again; `ErrFenced` then says that it was done. When the keeper has ended before the actors have, the
shard is not released.

`Keeper.Drain` does this for all shards at once and goes on renewing until the last one is gone. It tells first and
gives away later:

1. One renewal goes out early. It says that the copy is leaving. From now on the copy claims nothing.
2. The first shard is given away `Renew` + `handOverPause` (3.5 s) after the first confirmed renewal that says so. By
   then every healthy copy has renewed its own lease, has read this one and looks for the shards every half second. A
   renewal that was sent before the hand-over says nothing about leaving, so it does not start the wait. Until the wait
   is over the runs go on as usual, new turns included.
3. After that renewal the copy reads the leases once. When no other live copy takes shards, there is no wait. When the
   read fails, the copy waits.

The wait is part of the time of the hand-over. A caller that gives up before it is over hands nothing over. After a claim
whose answer was lost the copy goes on reading its shards until one lease length has passed, and gives back what it
finds; only then is nothing left. That time and the wait run side by side. When the time of the
hand-over is over, or the caller gives up, the copy stops at once and releases nothing more: an actor may still be in
the middle of a change. Its lease runs out, and the shards that are left are taken over as after a crash.

### A hand-over that is taken back

Evening out the load is worth no lost call. So when a shard is given away only for that, and its runs have not ended their
turn after 60 s (`evenOutLimit`), the keeper calls `Owner.Keep`. Nothing was given up until then: the copy still has the
fence, the store has heard of nothing, and the epoch stays. The runs begin turns again, and what waited is served at once.

- **Released or kept, never both and never neither.** The last turn can end at the moment at which the keeper asks. One lock of
  the engine decides. When the last actor has ended, `Keep` answers false, `Lose` returns true, and the shard is released.
  Otherwise `Keep` answers true, `Lose` returns false, and nothing is released. The copy drops the fence only after a `Lose`
  that returned true, so two copies never have the shard.
- **Not chosen again for ten minutes** (`keptFor`, a first value). The keeper gives away other shards meanwhile.
- **Only while the lease is proven.** A copy that has stopped takes nothing back until it may act again.
- **Never in a copy that ends.** `Drain` gives everything away, also a shard that it was giving away to even out the load
  before. Its own limit is the 60 s above.
- **A loop outside goes on.** The copy takes the last start from the journal and goes on with the loop that runs, as a next
  holder would ([external-loop.md](external-loop.md#when-a-side-goes-away)). No loop is stopped and none is started for it.
- **Until `Lose` has returned the shard counts as leaving**, so a second `Lose` never begins beside the first. When another copy
  took the shard in that short time, the owner is told again that it is lost.

### What waits during a hand-over

The copy that gives a shard away starts no run of it and begins no new turn. What comes for a run in this time:

| What comes | The run is here | The run is parked, or has only its place |
| --- | --- | --- |
| A stop | Does not wait: heard at the wake, or by the next sweep within 1 s. Then the 2 s of `StopGrace`, as always. When the turn ends before that, the next holder ends the run, and nothing began in between | The next holder ends the run, after the wait (a) or (b) below. Until then it does nothing and pays nothing |
| A message of a person | Read at once, and written into the journal at the end of the turn. When the turn ends before it was read, the next holder reads it from the store. The model gets it once | The next holder, after the wait (a) or (b) below |
| A yes of a person or of the host | A run that waits for one gives its place up at once. `Approve` answers false, and the next holder gets the yes from `Lifecycle.Resume`. A yes that was taken before the shard began to leave is used here | The next holder, after the wait (a) or (b) below |
| A right that was taken away, an emergency stop | Do not wait: both are asked before each call of a tool and before each try of a model step, here as without a hand-over. A call that runs goes to its end. No further call begins, the results that are there are written, and the run parks | The next holder, after the wait (a) or (b) below |

How long it is until there is a next holder depends on why the shard is given away:

- **(a) The copy ends** (`Keeper.Drain`). Every run of the shard has ended its turn, 60 s (`shard.HandOverLimit`) after the
  hand-over began at the latest, and the shard is claimed. When the 60 s are over with runs still at work, the shard is taken over as
  after a crash, one lease length later.
- **(b) The copy gives single shards away to even out the load.** The wait is the longest turn of the runs of that shard that are here,
  and then the shard is claimed. After 60 s there is no next holder: this copy keeps the shard and serves what waited itself,
  [as said above](#a-hand-over-that-is-taken-back).

A signal takes effect once. The old holder writes a message into the journal before the row says that it was applied, and the next
holder looks into the journal first. A stop ends the run, and a run that has ended is not taken up again.

## What the engine promises the keeper

`shard.Owner` is the engine as the keeper sees it.

- `Adopt`, `Suspend`, `Resume` and `Load` return at once. While one of them blocks, no renewal goes out, and the copy
  stops. That is wanted: an engine that hangs loses its shards.
- `Load` counts the runs of an adopted shard as soon as they are listed. The next claim is judged by that number.
- `Lose` returns when no actor of the shard will write again. While `Fence` still answers, the actors end their turn
  first; when it no longer does, they stop before their next write. One wait does not let its turn end: a question about
  the rights of a run that is still open at the first look (250 ms) ends with `ErrLost`, inside a turn too. The answer of
  `Fence` can change while `Lose` runs. `Lose` returns true when the engine has nothing of the shard any more, and false
  when `Keep` came first.
- `Keep` returns at once, like `Adopt`. After true the engine has the shard as before: runs that had given their place up take it
  again and their time goes on counting, and a recovery that the hand-over broke off begins again. It answers false when no
  `Lose` runs or when the last actor has ended.
- `Lose` does not cut a takeover short: the intervals that a dead copy left open are closed before it returns. After the
  release nobody could tell when that copy died.

## The rules a test checks

A copy *acts* for a shard when `Valid` is true and `Fence` answers for it.

1. At no moment of true time do two copies act for one shard.
2. A copy that acts for a shard holds it at the store under the epoch of its fence.
3. No copy acts `StopAfter` or longer after it sent its last confirmed renewal, on its steady clock.
4. A copy sends at most one renewal per `Renew`, and one more when a hand-over begins.
5. `Adopt` is called only while the copy acts for the shard, and not before an earlier `Lose` of it has returned.
   `Suspend` and `Resume` take turns, beginning with `Resume`.
6. When faults end, every shard gets a copy that acts for it, and no copy keeps more than its share.
7. A hand-over that is taken back ends in exactly one way: the shard is released, or it is kept under the same epoch.

`shard/lease_test.go` checks the first six after every step of the simulator, over 2,000 seeds with late messages, broken lines,
frozen, killed and leaving copies, clocks that are ten percent off, and a change of the store's primary. For the seventh
`TestAShardIsReleasedOrKept` in `shard`, `TestTheLastTurnEndsWhenTheShardIsKept` in `engine` and the scenario `kept` let the last
turn end around the moment at which the shard is taken back.

## The statements

Each method of `runstate.Store` is one atomic step. **F** marks a fenced one. A step that is fenced, refused, or a repeat
writes nothing. "Writes" is how often a run makes the step, for a run with six changing calls, two of them outside,
each in a turn of its own.

| Step | F | What it protects | A repeat | Writes |
| --- | --- | --- | --- | --- |
| `RenewLease` | | A lease is measured on one clock, the store's | Renews again | Per copy |
| `ClaimShards` | | One holder per shard; the epoch rises with each claim | Finds nothing left to take | Per copy |
| `ReleaseShard` | F | A copy gives away only what it holds | `ErrFenced` | Per copy |
| `Leases`, `ShardsOf` | | Reads. A dead copy's lease stays readable, for its last renewal. The grants of a copy stay readable, for a claim whose answer was lost | | 0 |
| `HolderOf` | | A read of one shard, for `Wake` only. The answer is advice: it can be old, and no rule of safety rests on it | | 0 |
| `RunsOfShard` | F | Every run that needs its holder is found, also when a wake-up was lost | | 0 |
| `Order`, `Run`, `SpentSeconds`, `FaultSeconds`, `ChangesOfOrder` | | Reads. An order or a run of another organization is not found. `Run` also answers for a shard that the caller does not hold: whoever packs the journal of an ended run asks it | | 0 |
| `PaymentsOfTree` | | A read of the payments of a whole job tree, each with the line of its run. A row whose line is not known comes without one and is never left out | | 0; one read for an answer with a payment |
| `BeginRun` | F | Only the holder starts a run, and only a placed one. An open interval that is not the holder's own ends at its own start, and one opens when none is open ("Held time") | Returns the run | 1 |
| `AckSignals` | F | The number only rises, and never above the signals that were counted, so no later stop is lost | Nothing | per signal |
| `PlanChanges` | F | No changing call starts without its row; one row per key. All calls of a turn go in one step, and the flags of the run reach the order with them | `PlanExists` with the first row | 6 |
| `SettleChange` | F | Done and refused are final; the first result stays. A result is kept for a change outside and for a command of the sandbox (`KeepsResult`); such a command that is done without one takes the first that comes | Nothing | 2 |
| `Park` | F | Run, interval, order and due time change together; a parked run holds no place | Nothing | per park |
| `EndRun` | F | A run ends once, and its order is closed at most once. When the journal store refused to list the journal, the same write marks the row (`JournalNotListed`) | The first result | 1 |
| `JournalsNotListed` | | A read of the ended runs with that mark, of all shards. The store finds them without reading the other rows, and never deletes a marked one | | 0 |
| `NoteListed` | F | Takes the mark away, after the journal was listed | Nothing | 0; one after such a failure |
| `CrashInterval` | F | The gap until the takeover counts for nobody. It closes what the holder before left open and opens an interval when none is open. The one of a run that is still placed ends at its own start | Nothing | per crash and per hand-over |
| `PauseInterval` | F | A run that waits for its turn among those that are taken up alone holds no time. Only a placed or running run | Nothing | 0; per takeover of a run with 2 tries or more, and before such a run is begun |
| `CountTry` | F | A reading of a journal that can kill the copy is counted before it is made; one per epoch, never above `MaxTries` | Adds nothing | 0; per takeover of a running run, visit of a parked run and packing by the sweeper |
| `ReturnTry` | F | A survived reading of a parked or an ended run leaves the number as it was | Nothing | 0; after each such reading |
| `ClearTries` | F | A run that got further starts again from 0 | Nothing | 0; once after a count |
| `NoteSandboxSeconds` | F | Only an open interval takes the note, and the notes of a run never pass the time it has held | **Adds again**, up to that bound | per use of a sandbox |
| `NoteSpare` | F | Only an open interval takes the note; no number goes down and lost time is at most the held time | Nothing | when a spare machine is left or lost |

With the order and the first place, which the platform writes, such a run makes 12 steps. The budget is 14 (FG28), and
a test counts it on the store in memory. The 12 steps write 16 rows.

`PlanChanges` under a lost shard returns `ErrFenced` and also the outcome "fenced" for every plan, so that a caller who
looks at only one of them does not start the call.

`PlanChanges`, `Park` and `EndRun` join the flags of the run into its order (`runstate.Flags`): private data was read, and the hosts
that were reached. Flags are only added, each host stands once, and a repeat adds nothing. So a further attempt, and whoever
places a sub-job, finds on the order what every attempt before has read (FG51). `EndRun` also appends the failure of the attempt
to those of the order (`FailureFingerprint`), once.

An outside change is settled with the reference of its result. An inside change needs no second write: its result is
read from the owner by key. When it is settled all the same, the reference is not kept.

## Refusals

| Error | Meaning | The caller |
| --- | --- | --- |
| `ErrFenced` | The shard is held by another epoch | Stops every actor of the shard |
| `ErrInput` | The input breaks a rule whatever the store holds, for example an order that is done without evidence | Has a fault; a repeat gives the same answer |
| `ErrState` | The present state does not allow the step, for example parking a run that has ended | Reads the state again |
| `ErrNotFound` | The organization has no such order, run or change | Has a fault |

The fence is looked at before the run: a copy that lost its shard learns that and nothing else.

## States

A run: placed → running → parked or ended; parked → placed again, or ended. A parked run ends without a place (FP5). A
placed run is begun before it parks, except for `core.ParkHandleUnavailable` (`RunMayPark`), and a stop may end it while
it is placed.

An order, with the moves a platform makes outside the engine:

| From | To |
| --- | --- |
| Not released | queued, not finished, cancelled |
| Queued | running, not finished, cancelled |
| Running | parked, waiting for proof, done, not finished, cancelled; queued for the next attempt; not released (RC80) |
| Parked | queued, running, not finished, cancelled |
| Waiting for proof | done, not finished, cancelled; queued when a refused draft is done again |
| Done | nothing |
| Not finished, cancelled | queued, when the order is opened again; not a sub-job whose placing run has ended |

- Only a run with the outcome "finished" makes its order done, and only with evidence. Only a failed or superseded run
  sends its order back into the queue; a limit or a stop is not repeated by itself.
- When an order was closed outside while its run worked, the first close stays as it is. The run can still end, and it
  can no longer park.

A change: planned → done, unknown or refused; unknown → done or refused.

## Steps of the platform about a parked run

A parked run belongs to the platform. It makes each step below in a transaction of its own, with the conditions of
`runstate/rules.go`; `mem.Database` has them for tests.

- **Taking an order in (FG49, FG58).** The platform asks `CheckPlace` in the step that writes the order. A sub-job names the run that
  placed it (`OrderRow.ParentRun`), that run is a run of the order above, and the sub-job has the root order of the order above. A run
  that has ended places nothing any more (`ErrPlacerEnded`): its end took its open sub-jobs along, and the next attempt can work. An
  order that is no sub-job names no run. The platform takes the run from the handle of the caller, never from an argument of the
  model. The call that places a sub-job is a call that changes something, so its row is written first. A run whose journal is lost
  and that has no row begins again under its own id, and two sub-jobs that it placed would then belong to one attempt.
- **Waiting for sub-jobs (FG49).** A run that parks with `ParkSubJob` waits for every open order whose parent is its own order
  (`KeepsWaiting`). `Park` reads those orders before it changes its own row, and holds them until its step is over. When none
  is open, the due time of the run is now, so a sub-job that ended first is not missed. `WakeParent` makes the parent due when
  the last sub-job is closed. It is a step after the end of a sub-job, never a part of it: a parent that parks and a sub-job
  that ends would wait for each other's rows.
- **The end of a run takes its open sub-jobs with it (FG49, FG58).** Whatever the outcome of a run was, every open order that it
  placed is cancelled (`TakenAlong`). That is a step after the end, never a part of it. In one transaction it sets
  `OrderRow.PlacerEnded` on each of these orders and closes those that nobody works on. Then it stores a stop for the run of each
  other one, under the id of the ended run. Such a run ends as stopped, a call in flight is not cut, and `CloseWith` closes its order
  as cancelled. That is the end of a run too, so the rule goes on one level down. A sub-job that comes to its end by itself first
  stays done or not finished. A sub-job that was closed from outside while its run works is closed, but that run goes on: it gets the
  stop too, and the order stays as it was closed, without the mark. A parked run has not ended, and neither has one whose shard changes
  hands or is kept.
- **A sweep repeats that step** for every order whose placing run has ended and that is open or has a run that has not ended
  (`mem.Database.LeftBehind`). So nothing is lost when a process dies between the end and the step, or between
  the mark and the stop. A repeat changes nothing.
- **A sub-job whose placing run has ended stays closed (FG49, FG58, RC78).** The platform asks `CheckMove` in the step that changes an
  order from outside, with the run that placed it. Opened again, such a sub-job would work beside a later attempt that can have placed
  the same work anew. The refusal says what a person can do: open the order above again, or give the work anew.
- **No place while an order below is open (FG49, FG58).** The step that writes a run asks `HoldsPlaceBack` first, in the same
  transaction: a root order waits for every other order of its tree, a sub-job for every order right below it, until that order is
  closed and its newest run has ended. An order that was closed from outside can still have a run at work, and that run can pay. The answer
  is `ErrOpenBelow`, the order stays in the queue, and it is due again after `OpenBelowRetry`. This rule does not lean on the two
  steps above, which only make the wait short. It keeps two attempts of one tree from working at the same moment.
- **A person answers about a change (FG33).** `DecideChange` takes the answer only while the run is parked with
  `ParkChangeUnknown` and the row waits for one (`CheckDecision`, `Undecided`). There are two questions. Of a change whose row
  is unknown a person says whether it was made: "not made" makes the row refused, and the call may be made again; "made" makes
  it done, with a result that says so. Of a change that was made and whose result is lost (`ChangeRow.ResultLost`, which the
  engine sets with `MarkResultLost` before it parks) the only answer is to go on without the result: the row stays done, it
  is never turned into not made, and the engine tells the model what is known. An owner of the tool that knows the result
  again before a person has answered ends the question; after the answer it is not asked any more. The step that writes an
  answer sets `ChangeRow.ByPerson`, and no other step does. The first answer counts. Nobody can answer for a command in a
  sandbox. When no row of the run waits for an answer any more, the run is due now.
- **`ParkHostHolds` is ended by the host.** It holds a planned call for a reason of its own, such as a connection that is
  away or a limit that is closed. When that is over, the platform gives the run its place again and the call its yes
  ([turn.md](turn.md), "A call that waits for a yes"). The engine writes no due time for this park.
- **`ParkEarlierPayment` is ended by the answer of a person (FG58).** `ParkInput.Earlier` names the payments of earlier attempts
  because of which a call waits, also those of other orders of the job tree: the keys of the 20 newest rows, and how many there are. The platform makes one request from these
  rows. No rule and no agent answers it, and no answer in time is a no
  ([turn.md](turn.md), "A call that waits for a yes"). The same holds for a park with `ParkApproval` whose `ParkInput.Earlier` names
  rows: there they are other changes to the same outside target. A platform's own store keeps `ChangeRow.Money` as the plan had it.
- **`ParkModelConnection` is ended by a person only.** The account is used up, the credential is refused, or the provider has no
  model of that name. Time mends none of them, so a platform that gives parked runs their place again by itself leaves this
  reason alone.

## A request to close an order

An order keeps a standing request to close it (`OrderRow.CloseCause` and `CloseDetail`). Whoever takes such a request in
gives it to one step of the platform, `mem.Database.StopOrder`, with the opening of the order that was asked about
(`OrderRow.Opening`).

- While a run of the order lives, the step stores the stop for it, counts the signal and writes the request into the
  order. The stop is stored inside the step: a signal that is counted before it can be read would be lost.
- When no run lives, the order closes as cancelled at once. An order that is done stays as it is. One that waits for proof keeps
  its state, and the request is recorded: the proof under way may still finish it.
- A repeat writes nothing and gives the same answer. So does a request for an opening that is over.
- The order gets no further attempt: the end of its run closes it as not finished where it would go back into the queue
  (`CloseWith`), a move into the queue without a run does the same (`AfterMove`), and `PlaceRun` refuses it. A run that
  had done its work still counts.
- Only a person takes a request away (`MoveOrderByPerson`): by opening a closed order again, or by sending an order that
  waits for proof back to work. A program that sends an order that waits for proof back leaves the request (`MoveOrder`),
  and the order closes as not finished. A program cannot open a closed order that has a request and no run that lives:
  the move is refused and nothing is written, so the order keeps its first close (`StaysStopped`). Every opening of a
  closed order begins a new opening.

## Held time

What counts is described in [limits-and-clock.md](limits-and-clock.md). The store keeps it as intervals. A run that is
placed or running has one open interval, with two exceptions: while it waits for its turn among the runs that are taken up
alone it has none (`PauseInterval`), and a placed run that got its place on a free shard has none until it is begun. Any
other run has none. No interval opens without a holder.

- An interval that a crash ended stops at the last sign of life, but not before it began and not after the store's
  time. The sign may be the time of a journal entry, which a copy's own clock wrote.
- `CrashInterval` on a run that is still placed ends the interval at its own start, with no held time: the sign of life is
  that of the copy and not of the run, and nobody has worked in a run that had not begun (`CrashEndOf`).
- `EndRun` on a run that is still placed, one that was stopped before anybody began it, ends the interval at its own
  start, with no held time and the cause "ended" (`RunEndOf`). In every other state it ends the interval now.
- `Park` on a run that is still placed, one whose job handle does not open, ends the interval at its own start, with no
  held time and the cause "parked" (`RunEndOf`). In every other state it ends the interval now.
- Lengths are added first and cut to whole seconds once.
- A release leaves the intervals open. The next holder ends them at the time of the release with `CrashInterval`, and
  the gap counts for nobody. When the new holder dies before it has done so, the holder after it closes the interval
  although an earlier copy began it.
- `PauseInterval` closes the open interval and opens none. The one of an earlier holder ends where `CrashInterval` would
  end it (`PausedAt`); one of the present holder, and any one when no time is given, ends now. `CrashInterval` and
  `BeginRun` open an interval when there is none, so the wait is in no interval. The one of a run that is still placed
  ends at its own start (`PauseEndOf`).
- A place and a takeover can cross: a run gets its place for one holder and another one begins it. In the move from
  placed to running, `BeginRun` asks `CrashClosed` about the open interval. One that the present holder did not begin since
  it took the shard ends at its own start, with no held time and as closed by a crash, and one of the present holder
  opens. Nobody has worked in a run that had not begun. On a run that is running, `BeginRun` closes no interval: that is
  the work of `CrashInterval` at the adoption, which knows the last sign of life.

## Takeover

`Owner.Adopt` starts it. It gets the grant, which names the copy that held the shard before (`Previous`), and says when
that copy gave it away (`ReleasedAt`). The row of the shard keeps both:

| Step | `Previous`, `PreviousEpoch` | `ReleasedAt` |
| --- | --- | --- |
| `ReleaseShard` | The copy that releases, and its epoch | Now, on the store's clock |
| `ClaimShards` of a free shard | Stay as they are | Stays |
| `ClaimShards` of a shard of a dead copy | The dead copy, and its epoch | Zero |
| A shard that nobody ever held | Zero | Zero |

**A takeover is a grant with `Previous` set and `ReleasedAt` zero** (`ShardGrant.Takeover`). Only then `Adopt` also gets
the lease of the copy before, as it was when the shard was taken; `Lease.RenewedAt` is that copy's last renewal. When
the copy came back and renewed before its lease was read, that renewal does not count: the time given is one lease
length before the takeover, the latest at which the last one can have been. The other grants come without a lease.

The holder before may be the same copy: it can take back a shard that it gave away. No method returns the intervals of
a run, and none is needed: `CrashInterval` gets `Previous`, and `ReleasedAt` after a hand-over, or the last sign of life
after a takeover.

The next holder reads the journal of each run, closes the open tool keys at their owners, and asks the model again
where an answer was lost. The held time of the dead copy ends at its last sign of life; the next interval begins with
the new holder.

`engine/recovery` does this for every shard that had a holder, also after a hand-over. For the runs that only have their
place it ends the held time of the holder before; only then `Engine.LeftOver` lets them start. For each run in progress
it keeps this order, and after an error it begins the run anew:

A run that waits for its turn is not looked after like this yet: its held time is paused first, and when the turn
comes a new interval opens before the journal is read.

0. After a takeover, and only then, count it on the run (`CountTry`), before anything of the run is read. See
   [A run that gets no further](#a-run-that-gets-no-further).
1. Read the journal. When a model has to be asked again, wait for a slot: all copies of an installation together ask for a
   fixed number of runs a second (`recovery.Config.AsksPerSecond`).
2. End the held time of the holder before (`CrashInterval`). So the wait for the slot belongs to nobody. When the shard
   has to be given away again, this is still done for every run, and nothing after it.
3. Ask `Lifecycle.Settle`: when the journal ends with a park or a close entry that the row does not show, the write is
   made and the run is not taken up. The engine holds to the same for a parked run that it has: a close entry ends it,
   whatever the outcome, when a person says go on and when a stop or another signal finds it parked, except a stop by the
   row alone, which reads no journal.
4. Look for entries that were lost, and close the keys of calls whose answer is in no journal.
5. Write the `open` entry of the new epoch, which names the last entry that counts. From here on nothing that the holder
   before still writes has a part in the run.
6. `Engine.TakeOver`. The engine closes the keys of the last answer, because their results belong into the conversation.

Runs that a person waits for come first, then ordered work, then background work, over all shards that a copy takes over
at the same time. A run whose journal does not answer parks.

### A run that gets no further

A run that kills its copy would go from copy to copy without an end, and take the runs beside it down each time. So the
store counts the takeovers of a run since it last got further (`RunRow.Tries`):

- `CountTry` adds one, at most once under an epoch, in a write fenced like every other. A planned hand-over adds nothing.
  It also takes parked and ended runs: every reading of a journal can kill its reader, so the visit of a parked run and
  the packing of an ended one are counted before they are made.
- `ReturnTry` takes back what such a reading of a parked or ended run added, once the reading is over and the copy lives.
  So a survived reading raises nothing, and it sets nothing to 0 either. The count of a takeover is never taken back.
- `ClearTries` sets the number back after the journal took an entry of real work: an answer of the model, a result of a
  tool, or an answer to a question of a script that was not there before. The entry of a takeover, an intent and a
  replayed answer are none.
- All runs of a dead copy get one more at first. So a run with `AloneFrom` (2) or more is taken up after all others, one
  at a time on a copy, and the next one begins when the run in hand has got further, has parked or has ended, at the
  latest after 5 minutes (an estimate). So a death counts for the run in hand alone. A single step that takes longer than
  that lets the next run begin beside it, and a run that does not kill can then reach the limit and park. A person answers
  "go on": nothing is lost and nothing is charged. A line of many such runs is slower; it exists only after two deaths
  without progress between them.
- A run that waits for its turn has its place, but no open interval of held time: the wait is nobody's time. The ordinary
  line (`Config.AtOnce` runs at once) is not treated so; a wait there takes seconds and is held time.
- A run that stands at `MaxTries` (5) is not taken up again. It parks with `core.ParkNoProgress`, by its row alone and
  without an entry: its journal is not read, and its change rows stay as they are. `recovery.Stats.NoProgress` counts
  these parks.
- A run whose job handle the store cannot open (`runstate.ErrHandle`) parks with `core.ParkHandleUnavailable`, by its
  row alone and without an entry, also while it is still placed. The engine tries for `Config.HandleFor` first, and not
  at all when the handle is lost (`runstate.ErrHandleLost`); recovery parks it after its own tries. A stop ends such a
  run by its row. A new handle (resume) lets it go on.
- A parked run that stands at `MaxTries` because readings did not survive is looked at in the same way: by its row and
  the signals of the kind stop alone. Its park reason stays, other signals wait until it gets a place again.
- An ended run that stands at `MaxTries` keeps its number, so its journal is never read again, neither for the packing
  nor by the sweep. `lifecycle.Stats.NotRead` counts these journals: each is a fault of ours. The journal stays until the
  history days of its organization are over (`lifecycle.Deps.HistoryDays`) and is then dropped without having been read.
  Without that function, or with zero days, it stays. The packing right after the end of a run is not counted; when it
  kills, the sweep of the next holder counts.

A person answers. "Go on" sets the number to 2 (`GoOnTries`) and gives the run a place. The engine begins it through
the same line as the runs that are taken up alone, so it starts alone. That first take-up is not counted: if the run
kills again it is taken over three more times, each time alone, which makes four take-ups in all. A run that stands at 2
or more and is resumed after a park of another kind waits in the same line. "Stop" is the stop signal: the run ends by
its row alone, and its planned rows become unknown. A stop for a run with a place that still waits for its turn does the
same: the run is not begun, no `close` entry is written and the journal is not packed at once. A run that was in progress
when its copy died waits in the line of recovery, and a stop for it waits for the turn.

**A journal that lost entries.** A gap, a row that names a later entry than the last one, a change row without the start of
the run or without its answer: each says that confirmed entries are gone. Such a run does not go on and does not begin
again under its own id, because only the calls of a later attempt are compared with the change rows (FG58). Recovery
closes every key that is still open, writes what became of it, and ends the attempt; the life cycle decides whether
there is another one. The open entry that this writes is newer than the entry that the row names, so it carries the mark of
the loss (`Open.lost_part`). Until a close entry follows, the mark counts: a takeover, a resume and a stop after a cut
off end treat the run as one with a lost part (`journal.LostPart`), and it hands over no numbers. When a copy takes a
parked run up and finds this out itself, it gives the run to recovery. In the epoch in which the entries were written no
end can be written behind a gap; such a run parks. When a person stops a parked run like this, it ends by its row alone,
and nothing is written in the place of the lost entries.

**A change row without its answer.** One rule holds for every way back into a run, a takeover, a hand-over and a resume, and for
both loops, the engine's own and an external one; it stands in `engine/internal/unanswered`. A row that says done or unknown
means that a call started, so the run does not go on under its own id. For a row that is only planned the owner is asked first.
The run goes on when the owner refuses the key. An owner that gives no answer leaves a doubt: a change that must not be made
twice then counts as unknown, and the run ends as after a loss. The same holds when the tool gateway gives no plan, so that
nobody knows whether the call works in the sandbox. Only for a change that may be repeated, and for a call that is known to work
in the sandbox, the run goes on without an answer. The row says refused or done only when the owner said so; without its word it
says unknown.

A takeover can fall between a journal entry and the step that belongs to it. The new holder then makes the step again.
That is why a repeat of `BeginRun`, `Park`, `EndRun`, `NoteListed`, `CrashInterval`,
`PauseInterval`, `CountTry`, `ReturnTry`, `ClearTries`, `PlanChanges` and `SettleChange` is harmless.

## The store in memory

`mem.New(clock, shards)` makes the store; `Connect(runtime)` gives each engine copy its own view of it. Two points lie
around every step, so that the simulator can stop a copy there:

- `runstate/<Method>`: the copy dies before the step and has written nothing;
- `runstate/<Method>/answer`: the copy dies after the step, has written, and does not know it.

No lock is held at a point. The store's time begins at the wall clock and then follows the steady clock of its own
runtime, so it never goes back. It has the precision of a database, microseconds.

`AddOrder`, `MoveOrder`, `MoveOrderByPerson`, `StopOrder`, `PlaceRun`, `ResumeRun` and `NoteSignal` stand in for the
platform around the engine. They
decide nothing about the queue: whose turn it is, and whether an order may start again, is not their matter.

## What a store on a database must do the same way

- Use the functions of `runstate/rules.go` for the checks of an input, and write the same conditions into the
  statements for everything that depends on the stored state. A check before the statement does not replace it.
- Take the time from the database at the moment of the statement, not at the start of the transaction.
- Tell "fenced" from "exists already" in `PlanChanges`: an insert that skips a known key returns no row in both cases.
- Return in a repeated `EndRun` what the first one wrote, read back from the rows.
- Allow `EndRun` of a run that is placed: a stop ends a run that still waits for its turn (`RunMayMove`).
- Serve a request to close in one transaction with the order and its newest run, and keep it from counting the signal
  before the stop can be read.
- Accept a placed or running run without an open interval, and do not repair it.
- Open no interval for a free shard, and close in `BeginRun` the interval of a placed run that is not the present
  holder's own ("Held time").
- Charge nothing for a run that had not begun: `EndRun`, `Park`, `PauseInterval` and `CrashInterval` each end the
  interval of a placed run at its own start (`RunEndOf`, `PauseEndOf`, `CrashEndOf`).
- Answer `ErrHandle` or `ErrHandleLost` from `BeginRun` and `Run` for a run that has not ended and whose job handle does
  not open, and write nothing with it. Give an ended run without a handle and without an error.
- Let `Park` accept a placed run for `core.ParkHandleUnavailable` (reason 20) and for no other reason (`RunMayPark`).
