# Tools and changes

**Status:** `toolcall` plans and runs the calls of an answer, and finds the changes of an earlier attempt. The engine calls
it. After a takeover `engine/recovery` and `engine` settle the rows. Decisions: FG20, FG22, FG23, FG32, FG33, FG47, FG51,
FG58, FG59, RC19, RC26, RC91, X1, GR612, GR615, GR625, GR664.

The engine names no tool in its code. It learns the tools of a run from `port.ToolGateway`. A tool name is what the
model wrote; a tool of another tool server is called `mcp__<server>__<tool>`.

## The effect of a call

A tool declares what it means to repeat a call (`core.EffectKind`): it only reads; it may be repeated; it may be
repeated with a key; it must not be repeated. Reading calls of a turn run together, changing calls one after another
in the model's order.

## From an answer to its results

The package `toolcall` turns the tool calls of one answer into results, in two steps. The numbers are in
[limits-and-clock.md](limits-and-clock.md).

### 1. Planning

Every call of the answer is planned, in call order, from memory, **before the answer is written to the journal** and
so before any call starts. For each call, in this order:

1. **Repair.** One table maps a tool name to a repair function. Today it has one entry, `edit`, for the three odd forms
   that models send: `edits` as a JSON string, one edit object in place of the list, and `oldText` and `newText` at
   the top level. Tools of the tool gateway have no repair.
2. **Coercion and validation** against the schema of the tool.
3. **The size caps**: the arguments of one call have a largest size in bytes and a largest number of JSON values, both
   measured on the repaired and coerced arguments, the bytes that would be handed to `core.CanonicalJSON`.
4. **The plan of the tool's owner**, the key and the digest.

Repair comes before validation, because validation would refuse the odd forms. The repaired arguments are what is
validated, digested, journaled and sent; the tool host gets the one canonical form and repairs nothing. The digest
must come from one form, or a second attempt would not match the first.

A call that fails in planning gets its error result in its place in the call order. It gets no row and is never
started. The single journal write then holds every call of the answer with its key and digest, and the rows of all
changing calls are written at that moment. Everything about a takeover rests on that one write, which is why planning
cannot wait for the result of an earlier call.

### 2. Groups, and the check before the start

The planned calls are split, in call order, into groups: a group is a maximal run of consecutive reading calls, or
one changing call. Groups run one after the other. Inside a group of reading calls a bounded number run at the same
time. A changing call starts after every earlier call of the answer has its result.

The whole schedule runs inside `toolcall.Deps.Run`, one call of `Run` per answer. The engine builds no schedule of its
own. It supplies one function, the field `Deps.Check`: the lease first, then the before-call hook.

When the turn of a group has come, and before any call of that group starts:

1. `Run` asks whether the run was stopped: before each check, directly after it, and once more before the first call of
   the group starts. After a stop no further call is checked and no further call starts.
2. `Run` calls `Check` once for each call of the group, in call order.
3. For a call that `Check` allowed, the approval rule follows. `Check` comes before approval: a call that a hook
   refuses must never ask a person first, and a copy that lost its lease must not ask at all. The rule says whether the
   call waits for a yes, and whose ([turn.md](turn.md), "A call that waits for a yes"). A call takes a yes of its digest
   when it starts, also when it waits for none any more.

What `Check` can say:

- **Allowed.** The call may start.
- **Refused, with a text.** The call is not started. Its result is an error result with exactly that text, in its
  place in the call order; the refusal may also ask that the run ends. When it is a changing call, its row is settled
  as refused (`core.ChangeRefused`). The other calls of the group run. **A stop that arrives while the call is checked
  wins over its refusal:** the refusal and its wish to end the run are dropped, the call has no result, and its row stays
  as planned. Refusals of earlier calls stay (deviation entry DV-01).
- **An error.** That is not a result for the model. `Run` starts no further call, waits for the calls that already
  run, and returns the error. The rows of changing calls that were not started stay as planned, and the takeover rule
  settles them. A lost lease is reported this way. One error means a stop instead: when the context of `Run` has ended
  and the run was asked to stop, the check failed because of that, and `Run` ends as after any other stop.
- A missing `Check` allows every call.

**`Deps.Start` is asked once more, as the last thing before each call is handed to its tool.** Between `Check` and that moment can
lie a wait for the owner of an earlier change, a write of the row, a hook, or a wait for a place among the reading calls. The engine
asks there whether an emergency stop or a right that was taken away holds the run back ([turn.md](turn.md), "Steps 5 to 7"). An error of it
counts like one of `Check`: no further call starts, those that run go to their end, and `Run` returns the error with the results that are
there. The call that was held back has no result, its row stays as planned, and its yes is not used. A call that gets the result of an
earlier change does not start, so it is not asked for.

**What becomes of a yes.** `Deps.ApproveUntil` takes yeses with their ends, and one that has ended lets nothing start, also when
the end comes during `Deps.Start`: the call is then looked at as one without a yes. Every call that gets a result
takes a yes of its digest, also one that was refused or got an earlier result, because the journal is read that way after a takeover.
`Deps.Entered` names the digest under which the journal holds a call. A call that is planned otherwise now and needs a yes gets an
error result and does not start, its row is settled as refused, and the rest of its group runs
([turn.md](turn.md), "How long a yes counts").

**A before-call check never changes arguments.** `Check` gets the planned call and returns a verdict only. The digest
of the call is already recorded when the check runs, so a hook may refuse a call and may not rewrite it. This holds
for every call, reading or changing (deviation entry DV-22).

Results are recorded in call order, whatever order the calls finished in.

## Key, digest, row

- **Key.** `core.ToolKey` names one call for ever: organization, run, epoch, turn, and the number of the call in the
  turn. Calls to an owner carry its binary form of 43 bytes; stores and logs keep the text form.
- **Digest.** `core.DigestOf(tool, arguments)`, over arguments that `core.CanonicalJSON` (RFC 8785) brought to one
  spelling.
- **Row.** Before a changing call starts, its row is written under the fence, together with the rows of the other
  changing calls of the turn. A copy that lost its shard writes nothing and starts nothing. The row says whether the call works
  in the sandbox (`ChangeRow.Sandbox`): no owner knows the key of such a call, and nobody has to ask what the tool is to find
  that out.

## What the owner of a tool must do

1. A changing call arrives with key, digest and epoch.
2. The first time a key is seen, the owner stores key and digest together with the change, and keeps the first result.
3. The same key with the same digest gets the first result again. Nothing is changed. A first result that says the call
   failed is repeated as `ToolError` with the same body; `ToolReplayed` is only for a call that succeeded, or a repeated
   failure would read as a success.
4. The same key with another digest is refused.
5. `CloseKey` gives the result when the call was done. Otherwise the owner refuses the key from then on. It says "refused"
   only when its memory still covers the key. When the key is older than its memory, or it cannot tell, it says "unknown".
6. A key older than the owner's memory gets "expired", never a guess.
7. "Unknown" is allowed only for a call that was already sent to an outside system which gave no answer, and from
   `CloseKey` in the case of rule 5.

After "expired", and after "unknown" from `CloseKey`, the gateway looks the call up in its activity log. A hit gives the
result. Without one the answer stays unknown, and the run parks.

An owner proves this with the kit in `conformance/kits/owner`; see
[conformance/README.md](../../conformance/README.md).

A tool whose owner does not do this is declared as "must not be repeated".

## After a takeover, and in a second attempt

The next holder does not guess what became of a planned call: it asks the owner with `CloseKey`. When the result of a
call that must not be repeated stays unknown, the run parks and a person is asked.

A row can stand there without its answer: both are written at the same moment, and the copy died between them. Then no call
of the answer started. Or the answer was confirmed and the journal has lost it, and then a call may have run. The run cannot
tell the two apart, so the owners are asked and close the keys before the run goes on
([ownership.md](ownership.md), "A change row without its answer"). That also stops a copy that only stood still from sending
the call. A key that was closed is never used again; the model is asked once more, and the calls of the new answer get keys
of their own.

The tool gateway is never asked about the key of a call in the sandbox. It does not know such keys, and its answer would
say of a command that may have run that it did not. Such a call goes on under the key under which it was planned first, because
the sandbox finds it under that key. Only when its row has a result is it not sent again: the sandbox was lost, and the holder
before wrote down what became of the command ([sandbox.md](sandbox.md), "Two failures after each other").

**What counts as the result of `CloseKey`.** An owner that says "done" and gives a result with a status that is no answer of the
tool has not said what became of the call: that is "unknown". One function reads this answer everywhere (`port.CloseOutcome.Done`).
The row of a change outside keeps the result that was found (`toolcall.StoredResult`), so a further attempt gets it.

The rows of an order, over all its attempts, say what the agent changed. A second attempt gets the result of a change
that was already made instead of making it twice. A change that an attempt planned and never ran, by the word of
its owner, does not count. When a later attempt then made the same change, a further one gets the result of that.

**One earlier result is not handed back:** that of a call that placed a sub-job which was cancelled because the run that placed it
ended (`OrderRow.CancelledWithPlacer`, [ownership.md](ownership.md)). That sub-job has no result, and the model could never place it
again. So the call runs and places a new one. The engine finds the sub-job by the order that the earlier result names
(`port.ToolResult.WaitFor`). When a further attempt has placed it anew already, the result of that call is handed back. A sub-job
that ended by itself or that a person cancelled is handed back as before.

**A payment after an earlier attempt** (FG58, GT11). Code cannot know whether another payee is another debt, and money does not
come back. So a call waits for a person ([turn.md](turn.md), "A call that waits for a yes") when all of this holds:

1. It changes something outside, is no call of the sandbox, and moves money.
2. It got no result of an earlier attempt: no change with the same tool, target and arguments is left.
3. The job tree of the root order has a change row that is outside, is no row of the sandbox, moves money, was not refused, was made
   by a run that does not work in the same attempt, and gave its result to no call of this attempt. The tool may be another one.
   Neither the target nor the kind of effect matters.

**The same attempt.** A second attempt of an order can place the work of its first one anew, as a sub-job with other words. That is
another order, so the rows of one order do not show that the work is paid already. Every run therefore has a line
(`port.RunContext.Line`): the run itself, the run that placed its order, and the run that placed that one. Two runs work in the same
attempt when, for every order that stands in both lines, the same run stands there (`core.RunLine.SameAttempt`).

| The payment was made by | Counts |
| --- | --- |
| an earlier run of the same order | yes |
| a sub-job that an earlier attempt of the order above placed, or of the order above that | yes |
| the order above itself, in an earlier attempt | yes |
| a sub-job that an earlier attempt of this order placed | yes |
| a sub-job beside this one that the same run placed | no |
| the run that placed this order | no |
| a sub-job that this run placed | no |

A run without a line, or a row without one, counts as another attempt: a person is asked.

`port.ToolPlan.Money` says whether a call moves money: no, yes, or not known. Not known is the zero value and counts as yes, so a
gateway that forgets the field, and a tool that has no such mark, wait rather than pay. The change row keeps the value, because the
tool can be changed or gone when the next attempt asks. A row from before the field is not known.

`port.ToolPlan.Counted` says whether a call costs credits or is a call of an app, with the same values: no, yes, or not known,
where zero is not known and counts as yes. `journal.MayRepeat` is the only question whether the engine may run a command a second
time by itself: it says no when a call of the command changes something or is counted.

A row of the own order that is still planned is closed at its owner first (`CloseKey`), once in the life of a run on a copy. When the
owner says that the call never ran, the row does not count. A planned row of another order is not closed, because its run can be
alive and the question would cut into its call; it counts, with an outcome that is not known.

The engine reads the payments of the tree (`runstate.Store.PaymentsOfTree`) once for an answer that holds a call of points 1 and 2,
after it wrote the change rows of that answer. So of two attempts that plan a payment at the same moment at least one sees the row of
the other. A later attempt starts only when every order below its own is closed and its run has ended ([ownership.md](ownership.md)), so it finds the
payments of the earlier one settled. An earlier result for the same tool, target and arguments, and the wait for another change to the same target, stay within
one order.

When the new attempt first repeats the payments of the old one, it gets
their results, no row of point 3 is left, and nothing waits. This is still known when the run is read from its journal
(`Deps.Repeated`). `Stats.EarlierPayments` counts the parks, without an organization.

The rule about another change to the same outside target stands beside this one, for every tool. What stays open on purpose: a
change that moves no money and goes to another target is made and asks nobody.

A run that is taken up again gives a call whose row is done, with a stored result, that result, and asks nobody. A change
that a person said was not made (`DecideChange`, [ownership.md](ownership.md)) gets the result
`engine/change_not_made.txt`, and the model may call again, with a new key. For one that was made, the platform stores
`engine/change_confirmed.txt` as its result. The engine tells a person's "not made" from its own by a mark in
the row, `ChangeRow.ByPerson`. Only the step that writes the answer of a person sets it, together with the state. A refused
row without the mark was refused by the engine: its call was never made, and it runs again under a new key. No clock is
compared.

A change that was made, whose result nobody knows any more and about which a person said that the run goes on, gets a result
with the status unknown and the text `engine/change_result_lost.txt`: the change was made, what it returned is lost, and a
job that it placed is not known to run. The call is not made again, the change counts once, and the run waits for no
sub-job that nobody can name (FG33, FG58). A later attempt that makes the same call gets the same result as a reused one:
the owner of the key is not asked, nobody is asked again, and that attempt counts no change.

**When a run ends, no row of it stays planned** (FG33). A row that is known never to have been sent, because the run did
nothing behind the park of the same epoch, is refused; of any other nobody can say whether it was made. A park entry proves
nothing when the run parked by its row alone before in that epoch, which the journal shows by a resume with no park entry in
front of it, or with only takeovers between. The rows of a script's questions are closed when the call of the script has its
result; the owner of a change that may have been sent is asked first ([script.md](script.md)).

## Labels

A result says whether its content comes from outside (`port.TrustLabel`). The label and the flag "private data was
read" go with the run into later turns, summaries and attempts. The store joins the flags of a run into its order with the rows of
changing calls, at a park and at an end ([ownership.md](ownership.md)). An attempt of an order, and a sub-job, starts with
the flags that its order has (`StartContext`), and its sandbox has them before the first command. What a call of an answer
reads after the rows were written is written once more before the next call of that answer that changes something starts, so
that a sub-job never starts with fewer flags than its order has (FG51).
