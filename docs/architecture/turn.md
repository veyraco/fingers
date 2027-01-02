# One turn

**Status: built: the loop (`engine`), the life cycle of a run (`engine/lifecycle`), taking a run over from another copy
(`engine/recovery`, see [ownership.md](ownership.md)), the sandbox session (`engine/sandbox`, see [sandbox.md](sandbox.md)),
and compaction (`engine/compact/control`, see [compaction.md](compaction.md)).** Whoever runs the engine gives it these parts. Where one is
missing, the engine does the least that is right and parks a run that needs more, with a note that names the part.

A run is one attempt of a job order (FG9). It works in turns: one model call and the tool calls the model asked for.
No number is stated here: the limits are fields of `engine.Config`, and [limits-and-clock.md](limits-and-clock.md) is
the page that lists their values. Decisions: FG1, FG7, FG17 to FG27, FG31, FG33, FG41 to FG48, FG53, FG54, RC19, RC70,
RC74, RC87, S-072, S-101.

## Who does the work

- **One run, one task.** An actor (`engine/actor.go`) has one task, and only this task writes for the run (FG7). Other
  tasks leave messages in its mailbox, ring its bell, or halt it, and the sweep takes the pieces of a run that waits
  for long. They change nothing else.
- **Two layers.** `loop` decides what comes after what and calls no port. `host` is what it leaves to whoever runs it:
  the actor of a job, or in the tests the player of the recorded scenarios. So the scenarios test the code that jobs
  run.
- **Tool calls** go through `toolcall.Run`, once for the calls of an answer. It plans them, writes their change rows,
  starts them in the right order and cuts their results. The loop stands around each call: it tells the events, asks
  the hook, waits for the tool and gives it up.
- **No lock is held while something waits**, and no port is called under one.

## The state machine

`phase` in `engine/loop.go`. A move that is not in this table is a fault of the engine; it ends the attempt, never the
process. `TestPhases` states the same table.

```mermaid
stateDiagram-v2
    [*] --> start
    start --> check: a new run, or one whose last turn is complete
    start --> answer: the last turn is not complete
    check --> build
    build --> send
    build --> answer: a move of the host stands for the step
    send --> send: the step failed, next try
    send --> read
    read --> send: broke before its first part, or the conversation is too long
    read --> answer
    answer --> tools: a call may start
    answer --> results: no call starts
    tools --> results
    results --> answer: a person said yes while the run kept its place
    results --> check: next turn
    results --> done: the model asks for nothing
    done --> check: not done yet
    done --> over
```

Every phase can also go to `over`: a stop, a lost shard, a limit, a reason to park and an error end the loop from
anywhere. What happens then is in "How a stretch of a run ends". At each move the loop reaches the point
`engine/<phase>`, where the simulator can stop it.

| Step | Phase | Work |
| --- | --- | --- |
| 1 Check | `check` | In this order: the shard and the proof of the lease; a hand-over; emergency stop; rights that were taken away; limits; messages of people. From memory only, except the entry for a message that arrived and the question about the rights, for which the host may wait |
| 2 Build | `build` | The messages of the turn are encoded, each once, and added to the pieces. `ContextControl.BeforeStep` may compact; before each model step of a compaction the lease, an emergency stop and the rights are asked, as in step 3. Nothing that was sent before is encoded again |
| 3 Send | `send` | One `port.ModelStepper.Step`, after another look at the lease, an emergency stop and the rights |
| 4 Read | `read` | The stream becomes neutral events. Half a tool call never runs |
| 5 Record | `answer` | Journal write 1, and at the same moment one row in the run store for every changing call |
| 6 Tools | `tools` | Neighbouring reading calls run together, up to a limit; a changing call runs alone, in the model's order (DV-01). Before each call an emergency stop and the rights are asked again |
| 7 Record | `results` | Journal write 2, then the step records and the entries for the people who read the task |

A turn makes two journal writes however many calls it has. A changing call adds two writes of the run store: its plan,
and what became of it. Taking the place, giving it back and closing the run are written once each.

With a `port.Procedure` a step can be the host's instead of the model's: the run goes from `build` to `answer` with the
calls of a move, no request is sent, and the entry of the move stands in the journal before. Such a turn counts against
no step limit. The step limit is one of the model: when its steps are used up, a move that is written, or that the host
may still be asked for, is carried out first, and the run ends at the limit only where the model would be asked again.

## The order of the prompt

Tools; the stable parts in the order of `dialect.StableKind`, with a cache mark after the shared ones; the memory
core, with a second mark; then the order, the messages, and a mark that moves with the end (FG17). Everything up to
the second mark is fixed for the whole run. A change is a new message at the end, never an edit.

Behind the memory core the blocks stand in this order, and a run that is read back from its journal has the same bytes
(`TestHistory` for the blocks; `TestLargeResults`, `TestConversationIsDropped` and `TestAnotherCopyGoesOn` for whole
requests):

1. The opening of the run, if there is one; then the notice that memory was late, if it was; then the order.
2. For every turn: the messages of people that came since the last one, as they arrived; then the notices of the
   engine; then the answer; then its results in the order of the calls; then notices that came with the results.

The journal has them in the same order. A notice is in the `answer` or the `results` entry that follows it, a message
of a person in a `steer` entry in front of the answer, and the opening and the notice about memory are the fields
`opening`, `opening_cut` and `memory_late` of the first entry. The engine keeps no decoded message: once a block is
encoded only its piece stays, and whoever needs the conversation reads the journal (`Run.Transcript`).

## Step 1: what is checked

| Check | When it says no |
| --- | --- |
| The copy holds the shard under the epoch of the run (`LeaseView.Fence`) | The run stops here and writes nothing more |
| The lease can be proved (`LeaseView.Valid`) | The run waits, and looks again a moment later. The same before every model step and every tool call |
| The shard goes to another copy | The run leaves without a further entry; the next holder begins the next turn |
| Emergency stop, rights (`Definitions.Stopped`, `Access.StillAllowed`) | The run parks with the reason; an emergency stop goes first when both hold. Only `RightsAllowed` is a yes about the rights: see [the three answers](#the-three-answers-about-the-rights). The same before every try of a model step, those of a compaction among them, and twice before every tool call. The host may wait before it answers about the rights: see below |
| Limits | The attempt ends, see below |

### The three answers about the rights

`Access.StillAllowed` answers with `port.Rights`. Only `RightsAllowed` lets a model step, a tool call or the entry of a
compaction go ahead. The zero value is `RightsNotKnown`, and a number without a name counts as it.

| Answer | What the engine does | Park reason | Due time |
| --- | --- | --- | --- |
| `RightsAllowed` | The run goes on | | |
| `RightsRefused` | Parks the run; only a person ends that | `ParkNeedsApprovalAgain` | None from the engine |
| `RightsNotKnown`, or a number without a name | Parks the run for the service; nobody is asked. The note of the park is `engine.NoteRightsUnknown` | `ParkServiceDown` | Set: as for definitions that did not answer, later with each such park in a row |

The host gives such a run a place at its due time. It asks again before its first step, and a refusal then parks it for a
person. A hook learns of it as of a no (`ErrNotAllowed`), and a life cycle does not count the park as a try of a proof check.
An answer does not wait: a run that answers a question (`answers`) fails instead of parking, as with a refusal.

A yes that a person gave to a call before a park for `RightsNotKnown`, and that no call has used, is still good when the run
goes on: nobody is asked a second time because the host could not tell. The rights are asked anew before the call starts,
and a refusal ends the yes ([How long a yes counts](#how-long-a-yes-counts)).

### An answer about the rights that comes late

`Access.StillAllowed` gets a context, and the host may wait inside it, for example while it asks again about a change that
may concern the run (`askRights` in `engine/asked.go`).

- No model step and no tool call that the question is about starts before the answer is there. These are what leaves the run.
- The save of the run's own files into the store of the run goes on: it is no act for a person, and nothing is lost that
  way. The save gives no file and no memory to the organization: the engine hands the broker the sandbox and a position and
  gets back the name of the stored files (`port.Sandbox.Save`).
- The copy keeps its lease in the meantime, and proves it again before anything goes on.
- A stop of the run, a lost lease and a shard that goes to another copy end the context. The host returns at once then, and
  the engine counts no answer that comes after that. A program that ends hands its shards over, so its waits end too.
- An emergency stop that comes while a question is open is read again after the answer, and parks the run.
- A host bounds the wait itself. When its bound is over it answers `RightsNotKnown`.

### Limits

Limits are looked at once per turn, at its start, so a run ends after a whole turn and never inside one (FG45).

- **Turns** are counted by the number of the turn, which goes on over parking and over a change of the copy.
- **Held time** is that of the order over all its attempts, and that of this run. It is measured on the steady clock
  from the moment the run got its place, and closed intervals are added from the run store. Tools that run together
  count once, because the place is what counts.
- **Tokens, money and credits** come with every answer from the model service, which keeps the books
  (`port.LimitUse`).
- Near a limit (`Config.NoticeAt`) the model gets one notice about it, once for the whole run. A run that is read back
  knows from the journal which ones it had.
- **The same call with the same result** is counted by `toolcall`: first the model is warned, then the attempt ends.

## Steps 3 and 4: the answer

`again` in `engine/step.go` decides about a step that failed. An answer counts as begun when its first text, reasoning
or tool call has arrived. A fault of the connection or of the provider goes the same way before that moment and after it:
an answer that had begun is withdrawn. Its message ends with `StopWindow` and the fault, which tells whoever showed its
text that the text does not count; none of its calls runs, and no later request holds it (FG31). What it used is not
lost: the engine writes a journal entry of the kind `withdrawn`, adds its tokens to the totals of the attempt and writes
a step record with `Repeated` set, which a reader that counts turns leaves out. The count is the one of the last hop
when the stream ended; otherwise it is what the provider had said inside the stream, marked `Estimated`.

A stream that says nothing is such a fault. `Idle` in `engine/idle.go` gives a step 120 s (`Config.ModelIdle`) without a
sign of life: the time runs from the sending of the request until the stream is there, and inside each read of it. A byte
of any kind, a ping too, starts it again, so an answer that is written slowly is never ended, and nothing is counted while
the engine handles what it read. When the time is over, the context of the step is cancelled and the step fails with
`port.ErrProviderDown`. The engine puts this in front of the model of its runs, and the compaction in front of the model
that writes its summaries.

Silence alone has a count of its own. Three silent answers in a row of one step lead to the next model of the run, and
without one to the wait that an outage of the provider leads to, whatever the hook says of another try. The count is per
model and is read from the journal: a step that ended in silence writes a withdrawn entry that says so, also when no
answer had begun, before the wait for the next try. So a copy that takes the run over counts the same silences, each
once. An answer that broke for another reason after it had said something sets the count back, and so do a recorded
answer, a park, and taking the run up again after a wait; a step that fell silent counts, also when it had said
something before. Another fault that said nothing neither counts nor sets it back.

| What happened | What the engine does |
| --- | --- |
| Busy, or a fault of the connection or of the provider, before the answer began or inside it | Asks again after a wait: `ContextControl.OnModelError` names it, the provider's own wait is the least. All waits of a step together last at most `Config.RetryFor`; then the next model of the run's manifest; after the last one the run parks with `ParkProviderDown`, due at the earliest time that a busy model named ([limits-and-clock.md](limits-and-clock.md)) |
| The provider is switched off, the route moved without a usable pool record, or the connection was removed or paused | The next model of the manifest at once; after the last one the run parks. With a usable record the same model is built again for the pool and asked at once; the third move of a step counts as busy ([model-step.md](model-step.md#the-pool-of-a-route)) |
| The account at the provider is used up, the provider does not take the credential, or it does not know the model | Parks at once with `ParkModelConnection`, also when the manifest has another model, also when a question for a summary met it, and also inside an answer that had begun ([model-step.md](model-step.md)). The note of the park says what a person has to put right. For a used-up plan, or an account with a reset time, the park of a job has a due time instead: the run is looked at again then, and a person may wake it before. An answer does not wait, and ends as failed |
| The credential of the connection was renewed (`port.ErrRenewed`) | Asked once more at once, on the same model and under the same call; the repeat is no further turn. A second renewal for the same step, or one after the answer began, is a refused credential |
| A limit cut the answer (`port.ErrCut`) | Not asked again. The answer ends with `StopTimeLimit`, see below. When the step itself failed with it there is no answer, and the attempt ends |
| The limits cannot be asked | Tries as above, then parks |
| A limit is reached | The attempt ends with that limit |
| The conversation is too long: an error, `StopWindow`, or a finished answer that shows it (GR672) | `OnModelError` compacts and the step is asked again. The attempt ends when the request is still too long after a compaction was written, or when the hook gives up: nothing can be summarized, or the answer is no usable summary. When no model answered the question for a summary, the step is asked again as it is; the hook is asked at most three times in a turn, and at the next refusal the run parks |
| A refused request, or a final fault of the stream | The attempt ends |
| The answer is larger than a journal entry can be | Not asked again: the answer ends as failed, and none of its calls runs |

Before every try an emergency stop and the rights are asked again (`granted` in `engine/check.go`): the waits between tries can take
minutes, and so can a compaction in front of the first one. Anything but a yes ends the tries, and the run parks. The model steps of a compaction
are asked for in the same way, each try of each of them: `ContextRun.Ready` gives the hook the no as `ErrNotAllowed`, the hook does
nothing more, and the run parks with the same reason ([compaction.md](compaction.md#one-compaction)).

Why an answer ended decides about its calls (GR645, GR670):

| Stop reason | Its calls |
| --- | --- |
| `StopToolCalls`, `StopEnd` | Run |
| `StopMaxOutput`, `StopTimeLimit` | Do not run. Each gets the result `loop/output_limit_skipped.txt`. When a call was cut in the middle, it is dropped and the model gets `engine/output_limit_notice.txt` once |
| `StopRefused`, `StopOther` | Are dropped; the text stays |
| `StopWindow` | None of the answer is kept |

## Steps 5 to 7: calls and their results

1. **Nothing runs before write 1 and the rows are there** (FG31). Both are started at the same moment and both are
   awaited.
2. **Before each call** the lease is looked at, then the hook `CallHook.Before` is asked. Its refusal becomes the
   result: its own text, or `loop/blocked.txt`. A lost lease is an error and no refusal. Arguments are never changed
   (DV-22). **An emergency stop and a right that was taken away are asked twice for every call, whatever it does** (AD21, RC93):
   after the lease and before the hook, so that nobody is asked for a yes to a call that may not run, and as the last thing before the
   call is handed to its tool (`toolcall.Deps.Start`). Each reading call of a group is asked for at its own start. After a no
   no further call of the answer starts; those that run go to their end, the results that are there are written, and the run parks.
   The other calls stay open in the journal, and the row of a planned change stays planned, which means that it was never sent. When
   the run goes on, they are asked for again. The model is told nothing. The calls left after a takeover, a park or a yes go the same way. The proof and the close of a run without open calls are not asked.
3. **The tool gets a task of its own.** The run waits for its answer, for the time limit of the tool and
   `Config.ToolMargin` more, or until `Config.StopGrace` after a stop. What a tool says later is dropped. A reading
   call that says nothing in time gets `engine/tool_timeout.txt`; for a changing call its owner is asked, as after
   every lost answer (FG59).
4. **What `toolcall.Run` returns is what the model reads**, and it is journaled word for word. When the sealed entry
   of a turn is larger than `journal.MaxEntryBytes`, its largest results move into objects until it fits, the largest
   first: `org/<organization>/runs/<run>/results/<turn>-<call>`. The object is the body, byte for byte. When the
   result has text and images, the key ends with `.parts` and the object is a `veyra.fingers.journal.v1.ContentParts`
   message. The request still has the whole result.
5. **Images** are stored once per run under `org/<organization>/runs/<run>/images/<SHA-256 in hex>`; the journal has
   the key and the request has the bytes (DV-16).

### A call that waits for a yes

`toolcall.Run` stops in front of it. The results so far are written first. Then the run keeps its place and waits for
at most `Config.HoldLongest`, and for at most one part in `Config.HoldPart` of the held time it has left (S-101).
`Engine.Approve` brings the yes; it counts only for the call that the run waits for at this moment. After a yes the
same turn goes on with the calls that have no result, under the same numbers. Without one the run parks, and a later
yes comes with `Lifecycle.Resume` through `Run.Approve` or `YesRun.ApproveUntil`. The engine sets no due time for such a
park; the host does.

**The door takes each yes with its end** (`port.Yes`), as `Approvals.Approved` gives it; the zero time says that it has no
end. A yes whose end has come is none: the door does not take it, and the run goes on waiting. One that it took keeps its
end until the call is handed to its tool. Between the two lie the checks of the call and the two questions about the
rights, which the host may answer late. When the end has come at the last answer, the tool does not start: the run waits
for a new yes with its place again, and parks without one. Of several yeses for the call in one `Engine.Approve` the one
that ends first is taken, and the run gets that one alone. The end is not written into the journal. A copy that takes the
run over gets the yes from `Approvals.Approved`, so the host stores it, with its end, before it hands it to the door; the
new copy then decides by the same end and by the results in the journal.

The plan of the call says whose yes it is (`port.ApprovalNeed`). There is one yes for a call, and it carries no reason.

| The plan says | Who gives the yes | Entry in Updates | Park reason |
| --- | --- | --- | --- |
| `ApprovalAskPerson` | A person | `UpdateRequest`, "Needs approval" | `ParkApproval` |
| `ApprovalHostHolds`: a connection that is away, a limit that is closed | The host, when that is over. Nobody is asked to approve | `UpdateHostHolds`, "Waiting" | `ParkHostHolds` |
| `ApprovalHostHoldsAndAskPerson` | The host, when a person has approved and what it holds the call for is over | `UpdateRequest`, "Needs approval" | `ParkApproval` |

A call that would change the same outside target as an earlier attempt, with other arguments, needs a person, also when
the host holds it: the run then reads and parks as in the last row. Such a call that the plan did not hold reads and
parks as in the first one. In both cases the run parks at once, as after a payment.

**When an earlier attempt is the reason**, the run does not wait with its place. It parks at once, with an entry `UpdateRequest`:

- with `ParkEarlierPayment` at a call that moves money, while a payment of an earlier attempt, in any order of the job tree, is
  not repeated
  ([tools-and-changes.md](tools-and-changes.md), "A payment after an earlier attempt"),
- with `ParkApproval` at another change to the same outside target, also when every payment is repeated.

`Engine.Approve` takes no yes for such a call, so nobody can say yes before the reason is known. The park names the earlier
changes, in its entry and in `ParkInput.Earlier`. **A park whose `ParkInput.Earlier` names rows is answered only by a person**,
whatever its reason is: a host lets no rule and no agent give the yes, which comes through `Lifecycle.Resume`. The host makes the
request from the rows, never from words of the model.

**A no, or no answer in time**, is told by the host after it gave the run its place again: the before-call hook refuses the call
with `Refusal.Declined`. After such a payment the model reads `engine/earlier_payment.txt`, which names the earlier payments, and
the run goes on without the call. Otherwise it reads the text of the refusal. A run that goes on with neither a yes nor a no parks
again. No answer never ends in a payment.

A yes carries no source: `Engine.Approve` takes digests with their ends and `Run.Approve` digests alone, and the call that
starts takes the yes, whoever gave it. The engine can also add a person to a call that the plan only held, which the host cannot know from its
plan. Such a call gets an entry `UpdateRequest` and parks with `ParkApproval`. The host must not give its own yes to it
until a person has approved it.

`UpdateHostHolds` is the engine's word that only the host is waited for. It asks nobody for anything, so it does not count
in the badge. By it the host may give its own yes while the run keeps its place, under these rules:

- **The entry is about one call.** Run, step, number, tool and target name it. Another call with the same tool and target
  can need a person, so the host compares the number too, and gives the yes only for the digest of that call.
- **The entry is about one hold.** It counts from when it is written until the run parks or gets its place again, here or
  on another copy. A run that still waits writes it again. An older one says nothing: the call can need a person by now.
- **The entry can be missing.** A call without a named target and a run without a task write none, and one whose write
  fails is dropped. That does not mean that only the host's yes is needed. The host then waits until the run has parked
  and reads the park reason: `ParkHostHolds` allows its own yes, `ParkApproval` and `ParkEarlierPayment` need a person
  first.
- **The text decides nothing.** It is for people, and whoever shows it may word it anew.

One `toolcall.Deps` lives for as long as the copy has the run, so one yes lets one call pass (GR667). The call that
starts takes it, also when its new plan waits for nothing any more, for example because the connection is back, so a yes
is not left over when the call that it was for has started. A call that gets a result without having started takes it too:
one that a hook refuses, and one that gets the result of an earlier change. A call that a stop, a no or a wait for a service
held back has no result and leaves its yes. The result that the engine writes for it after a stop counts in the journal as every
result does, see below.

### How long a yes counts

A yes is a digest and its end (`port.Yes`). It lets one call with that digest start, before that end. Other arguments are another digest
and need a yes of their own. Every run that is taken up gets its yeses from the host (`Approvals.Approved`, through
`Lifecycle.Resume` and `ApproveUntil`), after a park and after a takeover alike, and the engine reads from the journal which of them
are used: never from memory, because another copy may have used them.

| In the journal, since the park that began the count | What it says about the yes for that digest |
| --- | --- |
| A result of the call, whatever it says | Used |
| A result that the engine wrote because the call was left without one (`aborted`) | Used: the call may have been sent, and the journal does not say whether it was |
| The call without a result | Not used by another: this call is the first that runs again, and the yes is its own. A change that had begun is settled first and has its result then |
| A question of a script with its result, or without one when its `script__run` has one | Used: nobody can tell whether the question had begun |
| A question that was planned anew with another digest | Used |

- **Only a park with `ParkServiceDown` leaves the count as it is**, whatever its note: the run waited for nobody, so a yes that no
  call has used is still good when the service is back, and a used one stays used. Every other park begins the count anew.
  The reason decides, never the note.
- **The rights are asked anew** before the call starts. A refusal parks the run with `ParkNeedsApprovalAgain`, and that ends
  the yes.
- **An end that comes while the call waits** for the last question before its start counts: the call then asks again.
- Of several yeses for one digest the call takes the one that ends first. Nobody knows which one the copy before took,
  so after a takeover those that end last count as used.
- **A call is planned again after every park.** When it then has another digest than its entry, or no plan, the yes for the
  digest of the entry counts as used, because the result will stand under that digest. When it still needs a yes, it gets an
  error result and does not start; the model makes the call anew (`toolcall.Deps.Entered`).
- A park that only the row of the run shows has no entry, so the count goes on over it. The host begins its own at that park, so
  a person can be asked once more, and no yes counts twice.

### What the source of the yeses must do

`lifecycle.Approvals` is the host's list of them. The kit `conformance/kits/approvals` looks at these rules.

1. It gives the same yeses every time it is asked, to every copy, until the run parks for another reason than
   `ParkServiceDown`. It says nothing about which are used: that is for the engine.
2. Each has the digest it was given for and its own end. An end that has come may be left in the list.
3. Over a park with `ParkServiceDown` the yes of a person stays in the list, also when a call may have used it. A host that
   leaves it out is safe: the person is asked again. Its own yes to a call that it held is left out behind such a
   park; its rule is asked again when the call waits again.
4. After a park for any other reason no yes from before that park is in the list. **The engine cannot see a broken rule 4:** the used ones
   are counted from that park on, so an old yes could let a second call pass.
5. The yeses of one run are never in the list of another.

## Stop and steer

Signals of people are rows beside the journal ([journal.md](journal.md)). The engine lists them only when there is
one: when it is woken with `WakeSignal`, when the sweep sees that the row of the run counts more signals than were
read, and once when a run is taken up. It also lists them once after a proof that is missing, before the run goes back
to the model: a host may store a stop with the answer of its check, and its wake comes later, so a model call could begin
in front of it. With such a stop the run ends as stopped; the notice about the proof reaches no model and no entry, so no
return is counted. Only a stop is taken from that read, and a read that fails changes nothing.

- **A steer message** waits for the end of the turn. Its `steer` entry is written, then the row says that it was
  applied, then the model reads it.
- **A stop** takes effect when it is read (FG54). The model step ends. No further tool call starts. A tool that runs
  has `Config.StopGrace` to answer; an answer in this time is its result, also when the change was made (DV-67). Every
  other call gets `loop/aborted.txt`. The transcript is then complete: answer, results, `steer` entry with the stop,
  `close`.
- **What became of a call that a stop cut off** is asked from its owner under its key, and the row says so: made,
  refused, or unknown. It never becomes "not made" only because of the stop.
- After a stop no waiting message is taken any more (DV-02), and nothing is prepared for another turn: no compaction,
  no request. Of the hooks only `SandboxSession.Flags`, `SandboxSession.Release` and `Lifecycle.Fail` are still
  called, and `CallHook.After` for an answer that counts.
- **A parked run** has no task. A signal gives it a short one, without a place: a stop closes it, a steer message
  stays where it is until the run is resumed. The stop does not wait for the journal: when the journal has a gap, cannot
  be read or takes no entry, the run ends by its row alone, and nothing is written behind the gap. Its journal is listed for
  the sweep like any other ([journal.md](journal.md), "A journal that cannot be read whole").

## How a stretch of a run ends

A stretch is the time one copy works on a run without a break.

| Why | What is written |
| --- | --- |
| The model is done | `Lifecycle.Finish` decides: more work, waiting, or the end |
| A limit | `Lifecycle.Fail` with the limit |
| A stop | The `steer` entry with the stop, then `Lifecycle.Fail` |
| An error, or a panic in the run's task or in a hook that it calls | `Lifecycle.Fail` with the error, which never reaches the model or a person. Other runs of the copy do not notice (DV-10) |
| A reason to park | `Lifecycle.Park`: the `park` entry, then the row |
| The journal cannot be written or read for `Config.JournalFor`, or what it says cannot be read | The row is parked with `journal_unavailable`, without an entry. The run stops before its next change |
| The shard is lost | Nothing |

A panic elsewhere ends less: in a tool it is a lost answer of that call, in `CallHook.After` an error result, and in
whoever listens to the events nothing at all (DV-11, DV-13). `Stats.Panics` counts all of them, and `Stats.LastPanic`
has the stack.

**The proof step.** The check and its parameters come from the order row. An order without a check waits for an outside
event or for a person, and no check is called. The exception is set-up work that has nothing to prove: an order of the kind
set-up that names no check and whose size is known to be 0 (`OrderRow.SizeZero`) is done when its run ends with a whole
answer, in the same write as the run, with an evidence that names no proof. A named check always wins. An answer that was
cut off goes back to the model as for an order of the kind answer, and after the last return the order ends as not finished.
A copy that takes the run over behind the close entry writes the same end again. A check that does not answer parks the run with `service_down`; the platform
gives it a place again at the due time, and the check is asked again without a call to the model. The tries are counted
from the parks at the end of the journal; a park for definitions that did not answer, for rights that could not be read
or for lack of room for the sandbox is no try and ends no row of tries. The pauses and the number of
tries are in [limits-and-clock.md](limits-and-clock.md).

**Sub-jobs (FG49).** A run whose call placed a sub-job of its order parks with `sub_job` after the results of the answer are
written. When it is taken up and a sub-job is still open, it parks again; when all have ended, the model is told once
(`engine/sub_job_ended.txt`) and reads the results with its tool. Nothing of them is copied into the journal.

The life cycle gives the sandbox back before it writes that the run parks or ends, so that the entry and the row can
name the saved files ([sandbox.md](sandbox.md)). The engine asks for it too, before `Lifecycle.Fail` and
`Lifecycle.Park` and after a `Finish` that ended or parked the run; the second call for the same end does nothing.
When the run store cannot be written, the write is tried again for as long as the copy holds the shard: a run whose
rows are not written must not go on.

## Shards come and go

`Engine` implements `shard.Owner`; [ownership.md](ownership.md) states the rules.

- **`Adopt`** returns at once. A task hands the grant to `Recovery.Adopt`, again after an error, and then starts the
  runs that have their place and wait. `Load` counts the runs of the shard as soon as they are listed the first time,
  which `Engine.LeftOver` does.
- **`Recovery`** gets the runs in progress from `Engine.LeftOver` and gives each to `Engine.TakeOver`, or ends it. From
  `LeftOver` on, new runs of the shard may start.
- **A run that finds its journal without confirmed entries** goes to `Recovery` as well, and never begins again under its id.
  Without a `Recovery` it parks.
- **While a copy leaves**, its runs go on, new turns included, until `Lose` is called for their shard. `Drain` only
  stops new runs.
- **`Lose`** ends each run at the end of its turn while the copy still holds the shard, and before its next write when
  it does not. The one exception is a wait for the answer about the rights: when it is still open at the first look
  (250 ms), it ends at once, inside a turn too, and the next holder goes on with the run. `Lose` returns true when no task of
  the shard is left that could write. A takeover it finds in progress comes to its end.
- **`Keep`** ends a `Lose` that still waits, which then returns false. The runs begin turns again, and a look through the
  shard serves what came in the meantime.
- **`Suspend`** starts no run. Runs that are here ask the lease themselves.

A run that leaves at the end of its turn loses nothing: the next holder writes an `open` entry and begins the next
turn. When calls of the last answer have no result, it goes on in the same turn, with the same numbers. Before that it
settles every change row of the run that has no result (`reconcile` in `engine/actor.go`), except that of a command in the
sandbox, which goes on under its key. It gives a turn whose answer is not in the journal another number, because its keys may be
used. A run with a change row of such a turn goes on only
when the rule in [ownership.md](ownership.md) allows it.

Memory: when a copy uses more than `Config.MemoryCeiling` of its limit, a run that has waited for `Config.IdleRelease`
gives up its pieces, and reads the journal again before it goes on (FG55).

## Live frames

While somebody watches a run (`port.LiveFrames.Watched`), the text of an answer is sent in frames, each with the text
of one `Config.LiveFrame`. Nothing of it is stored, and it may be lost (FG24). A frame is one JSON object:

| Field | Type | Meaning |
| --- | --- | --- |
| `v` | number | 1 |
| `turn` | number | The turn, from 1 |
| `seq` | number | Rises by one with every frame of a stretch, from 1. Two frames can arrive in the wrong order; a number that is lower than before with `state` `turn` begins another stretch |
| `state` | string, left out when empty | `turn`: a turn began. `thinking`: the model reasons; the reasoning is not shown. `tool`, `tool_end`: a call began, ended. `end`: the run stopped working here |
| `tool` | string, left out when empty | With `tool` and `tool_end`: the name of the tool |
| `text` | string, left out when empty | The next text of the answer. Such a frame has no `state` |

```json
{"v":1,"turn":2,"seq":7,"state":"tool","tool":"read"}
{"v":1,"turn":3,"seq":10,"text":"The numbers agree"}
```

A run that another copy takes sends no `end`. A step that is asked again shows its text again from the start, behind
the text that was thrown away; an answer that broke and one that turned out not to fit the model do that.

## Records

- `port.StepRecord`: one per answer and one per result. An answer that was withdrawn has one too, marked `Repeated`.
- `port.TimingRecord`: one per turn, with the time of the model, of the tools and of the place. A turn in which the
  run left its place has one for each stretch.
- `port.UpdateEntry`: for every call that changes something named, one entry when it starts and one with its result,
  and one when it waits for a yes, which says whether a person is asked or only the host is waited for. After
  `Config.UpdateEntries` changes one entry per stretch counts the rest (RC87), but a wait always has its own. A run
  that is no real work writes none, and no entry tells how long something took.

## The rules a test checks

| Rule | Test in `engine/` |
| --- | --- |
| A turn moves only as the table says | `TestPhases`; `enter` checks it in every other test |
| Every recorded scenario gives the recorded events, messages and requests | `TestScenarios` |
| An order runs from its place to its close; the journal, the rows and the requests agree | `TestJobOfTwentyTurns` |
| A run with six changing calls stays below the state writes that FG28 allows | `TestSixChangesAreFourteenWrites` |
| No tool starts before write 1 and its row; no model step and no tool starts without a proved lease | Every test on the rig: `ordered` and the guards in `rig_test.go` |
| After a stop no tool and no compaction starts; the run is closed | `TestStopBeforeTheNextTool`, `TestNoCompactionAfterStop`, `TestSignalsOfParkedRun` |
| After an emergency stop, or after a right was taken away, no call and no try of a model step begins: among the calls of an answer, while reads wait for a place, between the check and the call, with a yes, after a takeover. The run parks with its reason and makes each change once when it goes on | `engine/granted_test.go`; `toolcall/start_test.go` for the yes and the rows; `TestANoDuringACompaction` in `engine/compact/control` for the model steps of a compaction; the scenario `taken-away` |
| An answer of a tool within the grace after a stop counts; a later one does not, and the row tells what happened | `TestAnswerAfterStop` |
| A step that broke is asked again, before the answer and inside it; a broken answer runs no call and reaches neither the journal nor a later request; the third try gives a model up; three silences in a row do so on their own; a stop and a used-up limit hold | `TestBrokenStream`, `TestSilentStream`, `TestIdle`, `TestSilencesInARow`, `TestSilencesAcrossATakeover`, `TestWhereARowOfSilencesEnds`; `TestBrokenAnswerIsAskedAgain` in `cmd/fingers` |
| A conversation that is too long is asked again once after a compaction, and not for ever without one | `TestTooLong`; `TestFinishedAnswers` for the answers that show it; `TestTooLong`, `TestProviderStaysAway` and `TestNeverASummary` in `engine/compact/control` with real compactions |
| Sandbox calls go to the hook, files are saved after a turn, the sandbox is given back | `TestSandboxHook` |
| A stop ends a parked run whose journal has a gap, cannot be read or takes no entry; without a stop it stays parked | `TestStopOfParkedRunWithoutAJournal` in `engine/lifecycle` |
| Only a set-up order of size 0 without a check is done without a proof; a cut answer does not finish it; the end is the same after a takeover; a stop holds | `TestASetUpOrderWithoutACheckEndsAsDone`, `TestOnlyASetUpOrderOfSizeZeroIsDoneWithoutAProof`, `TestACutAnswerDoesNotFinishASetUpOrder`, `TestASetUpOrderIsDoneWithoutAProofAfterATakeover`, `TestAStoppedSetUpOrderIsNotDone` in `engine/lifecycle` |
| A stop stored with a missing proof ends the run before the model is asked again, in both loops, and counts no return; the signals are read once for each such proof | `TestStopStoredByTheCheck` in `engine/lifecycle`, `TestSignalsReadAfterAMissingProof` |
| One notice near a limit; the end after a whole turn | `TestLimits`, `TestRepeatedCall` |
| Tools that run together count once; a parked run holds no time | `TestHeldTime` |
| The wait for a person keeps both bounds; a quick yes goes on in the same turn | `TestApproval` |
| A call that the host holds waits on the same path, reads and parks as its own, and is made once with its key, after a park and after a takeover too | `TestACallTheHostHolds` |
| The entry of a wait says whether only the host is waited for, never when a person is needed; it is written again for each hold, and past the cap | `TestACallTheHostHolds` |
| After a payment of an earlier attempt, and before another payment to the same target, the run parks at once, names the payment, takes no yes beside the life cycle, parks again without an answer, and pays only after a yes; a no is told with the fixed text | `TestAPaymentAfterAnEarlierOne` |
| The store of the rows is told of the earlier payments, also when the copy died between the entry and the row | `TestAPaymentAfterAnEarlierOne`; `TestTheStoreHearsOfEarlierPayments` in `engine/lifecycle` |
| Eval, playground and trial runs write no entry and make no real change | `TestNoRealWork` |
| When the copy of a run dies, freezes or leaves, the run ends on another one, each change was made once, and the requests keep their bytes | `TestAnotherCopyGoesOn` |
| A panic ends one run, or less | `TestPanicEndsOneRun` |
| A result too large for an entry becomes an object, and the request has it whole after a resume | `TestLargeResults` |
| A run that waited under memory pressure sends the same bytes as before | `TestConversationIsDropped` |

## What the source of the definitions must do

`port.Definitions` is the host's reader of agent definitions, text layers and the model catalogue. The kit
`conformance/kits/definitions` looks at these rules.

1. For one manifest it answers with the same parts and the same records every time.
2. While it cannot be reached, also after a time limit of its own, `Parts` and `Model` return `port.ErrAway`.
3. A definition that cannot be had, because its version or digest does not match or the record is gone, is
   `port.ErrUnreadable`. It never answers with another text or record instead.
4. What one run reads depends on no other run: `Model` gets the manifest of the run, and what is gone for one manifest
   changes nothing for another.

A run does not fail for `ErrAway` or `ErrUnreadable`, and neither uses up its attempt:

| Error | What the engine does | Park reason | Due time |
| --- | --- | --- | --- |
| `ErrAway` | Asks again for as long as it tries a journal entry, then parks the run. The note of the park is `engine.NoteDefinitionsAway` | `ParkServiceDown` | Set: the host gives the run a place again then |
| `ErrUnreadable` | Parks the run at once. It takes no newer text and no other pair of the manifest | `ParkDefinitionUnreadable` (21) | None: a person looks |

This holds at every place that asks: the start of a run, a change to another pair, a hook that asks with `Route`, a run that
is taken up again. A stop of the run goes first.
After such an error no model is asked any more, also not for a summary: `ContextRun.Ready` returns the error.

For the yeses the two parks differ, also when they happen while a run that waited for a yes is taken up again
([How long a yes counts](#how-long-a-yes-counts)):

- After `ParkServiceDown` a yes that no call has used is still good, and `Approvals.Approved` gives it again.
- `ParkDefinitionUnreadable` begins the count of used yeses anew. `Approved` must not return yeses from before it: the person is
  asked again, and a yes that was used before the park could otherwise count twice.

