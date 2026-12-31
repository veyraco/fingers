# The external loop

**Status: built** (FX-29), except for the tool calls of scripts in a sandbox. Code: [`engine/external`](../../engine/external/doc.go)
and [`engine/external.go`](../../engine/external.go). Decisions: FG8, RC82.

Some model connections can be used only through a vendor's own SDK, which brings its own loop. A worker outside the
engine then runs that loop, with the SDK's tools switched off. `core.LoopKind` says which loop a run uses.

The order of the prompt, the fixed prefix, compaction, broken answers and the neutral transcript are the SDK's matter on
this path (FG17, FG19, FG20, FG26, FG31, FG46). Everything else is as for any run: one actor holds it, its changes have
rows, its limits hold, and the journal is what counts.

## Who does what

| The engine (`engine/external.go`) | The server (`engine/external`) | The worker |
| --- | --- | --- |
| Plans and runs a call, writes the rows and the journal, applies limits, access and the emergency stop, asks for the proof | Starts and stops the loop, answers its requests, decides what the end of a loop means | Runs the SDK loop, sends its calls, mirrors its session |

The worker makes three requests: `ExternalToolCall`, `MirrorSession`, `EndExternalLoop`. Each goes into the mailbox of the
run, and the run's own task answers it. So a run still has one writer.

## A start and its id

Several loops can run one after another in one attempt, and a copy can die at any moment while one is started. So every
request must say which loop it comes from, and the journal must know a loop before the worker does.

- **A start is written before it is sent.** The engine appends a `loop_start` entry (kind 12) and then calls `Start`. The
  position of the entry is the id of the start: `<epoch>-<number>`. Of two starts of a run the later one has the greater
  id, also after a takeover, compared as two numbers (`port.LaterStart`).
- **Every call has a result before the next start is written.** One that has none gets the aborted result. So a call
  without a result always belongs to the last start in front of it, and no loop gets the calls of another one.
- **The entry has the notices of the prompt** that no entry in front of it has. The life cycle counts there how often a failed
  proof sent the run back.
- **Only the last start is served.** A request with another id gets `engine.ErrOldStart`, and its loop ends without a report.
  When the id is later than the one this copy knows, the copy answers `engine.ErrLost`: it may have lost the run without knowing
  it yet, and must not end the loop of the next holder.
- **The worker runs one loop of a run.** `Start` with the id that runs changes nothing, with a later one it ends the older
  loop first, and with an older one, or one whose loop is over, it is refused with `port.ErrOldStart`. `Stop` ends the loop
  with its id only. `Running` says which loop runs and starts nothing.

The prompt of a start has what the session does not hold: at first the order, later the messages of people and the notices
since the last batch. When there are none, it is the text `engine/loop_continues.txt`. The order is not sent twice.

## A tool call

- Every call is a turn of the journal: an `answer` entry with the call and no count of tokens, then its results. Calls
  that wait at the same moment share one turn. The limit of turns counts these turns, so a loop with calls in parallel
  can reach it no later than its own `maxTurns`.
- The `external_call_id` stands in the journal. A repeated request gets the first result, also from the next holder, and
  whatever its arguments are.
- The answer says `stop` when a limit was reached, the run was stopped or parks, a batch of the session was lost, or a
  person sent a message (below). The loop then has 10 seconds for its last batch and its end.
  Every other call of that loop is answered with an aborted result and `stop`, also one that waited already.
- A notice that the engine or a hook has for the model during a call is written behind the last result of its turn, and a
  repeated request gets it again. One that comes at the end of a turn, such as that of a new sandbox, waits for the results
  of the next. One that comes while no loop runs stands in the prompt and in the entry of the next start.
- Notices about a limit that is near are the only ones that are not given on this path.
- **One yes lets one call pass**, a person's or the host's, also after a takeover: the next holder hears the yes again and leaves out those
  that a call with a result has used since the run parked last. An aborted call did not run and has used none.
  Only the mark that the engine sets on its own result in the journal says so (`CallResult.aborted`). A tool that answers with
  the text `loop/aborted.txt` has used its yes, whatever its status and its label are. An entry from before the mark counts as
  the answer of a tool, so a person may be asked once more.
- **A script names the call whose code asks** (`parent_key`, TL18). The loop of an SDK leaves it empty. The engine serves the
  call while that command runs; else the answer is `unavailable`.

## The mirrored session

Batches of the SDK's session are `sdk` entries of the journal, numbered from 1 without a gap. The engine never reads what
is in them. The answer to a batch is the number of the last one that is stored. A repeated batch is only acknowledged. One behind
a gap is no error: nothing of it is stored, it covers no call, and the number in the answer is below its own.

A stored batch covers every result before it, except those of the calls that it names as open (`open_call_ids`). A new
batch that comes while a call waits or runs and does not name that call counts as lost: nobody can say whether it knows the
change.

**A lost batch** ends the attempt after the tool that runs. What came behind the hole is not stored. The life cycle
decides about the next attempt, whose session is new; the change rows keep it from making a change again (FG58).

**An uncovered change** is one that was made after the last batch, or by a call that the last batch names as open. A loop
that is started again from the mirrored entries does not know of it and would ask for it again under another id, and FG58
looks only at the rows of other attempts. So no start is written while a change is uncovered. The attempt ends instead.

## When a side goes away

| What happens | What the run does |
| --- | --- |
| The copy dies or hands the shard over | The loop goes on at its worker, which repeats its request until the next holder answers. That holder knows the last start from the journal and serves its first request at once. Until one comes it asks `Running` |
| The copy takes a hand-over back and keeps the shard | It takes the last start from the journal and goes on with the loop that runs, as a next holder would. A call that waited for a yes waits again under its first key |
| `Running` gives the id of the last start | The run waits for a request, and asks again after 5 minutes without one |
| `Running` gives nothing, or another id | The loop is over. Its open calls are closed and a new one is started, or the attempt ends when a change is uncovered |
| `Running` gives an error | It is asked again for 1 minute. Then the attempt ends, as after a start that fails |
| The worker dies | After 5 minutes without a request the run asks `Running`, which gives nothing |
| The answer to a start is lost | `Start` is sent again with the same id. A request of the loop says as well that it runs |
| The answer to an end is lost | The worker reports the end again. That it is over stands in the journal, so the report is acknowledged and does nothing. When a later start stands there, it gets `engine.ErrOldStart` |
| The worker does not hear `Stop` | It is told again for 10 seconds, and at least twice; then the run goes on to its end |
| The run parks, for example for a yes | The loop is stopped and is over. When the run has its place again, a new start goes on from the mirrored entries |
| The journal has lost the answer entry of a call | The change row of the call shows it. The rule for such a row holds here as well ([ownership.md](ownership.md), "A change row without its answer"): when a call may have run, the attempt ends |

No holder starts a loop to find out whether one runs, and none runs an open call before a request of its loop has come. A
request that comes while the worker is being asked is served behind that answer, which may take 10 seconds.

A message of a person cannot reach a loop that runs. The next call without an uncovered change is answered with `stop`. When
the loop has ended, or has not done so for 10 seconds and was stopped, a new start has the message in its prompt.

The answer to an end goes out when the journal shows what it led to: the last text, the next start, the park or the close. A
copy that dies before that has not answered, so the next holder gets the report again.

### Two copies die

Copy A dies with an open call X of the loop S1, and the worker with it. Copy B takes over. The loop does not hold X, because
its last batch came before. Whatever happens to B, the change is made once:

| B dies | What copy C finds, and does |
| --- | --- |
| before it closed X | The last start is S1. The worker says that nothing runs. C closes X and writes a start S2 of its own |
| behind that, before the entry S2 | The same, and X has its result already |
| between the entry S2 and `Start` | The last start is S2, and the worker says that nothing runs. C writes S3. When the `Start` of B comes after all, the worker refuses it as older; when it came just before that of C, its requests get `engine.ErrOldStart`, and S3 ends it |
| when the loop S2 runs | There is no open call. The worker names S2, so C waits. The loop asks for the change under an id of its own, and it is made then |

When X was made before A died, its row says so. It gets its result, no batch covers it, and no start is written any more. The
attempt ends, and the rows of changes protect the next one (FG58).

### What stands in memory only

Everything that decides whether a call runs comes from the journal: the last start, whether its loop is over, whether a batch
came behind it, the known calls, the open calls, the uncovered changes. The rest is lost with the copy, and does no harm:

| In `engine/external/loop.go` | Why it may be lost |
| --- | --- |
| The requests that wait (`box`, `busy`, `held`), and what `stored` compares them with | A request without an answer comes again |
| That the loop was told to stop (`told`) | The next holder tells it again at its next call: the reason stands in the journal or in the signals |
| That a batch was lost (`lossy`) | The worker says so with every batch until one is stored |
| That the loop is gone (`gone`, `noted`) | The next holder asks `Running`, or gets the report of the end again |
| Whether this copy started the loop (`here`) | A loop that stops by itself without a new batch ends the attempt, but only at the copy that started it. The next holder does not know who told the loop to stop, and starts it once more |
| When the worker is asked next (`look`) | The next holder asks at once |

## What the worker has to keep

1. Every request has the id of the start of its loop. Ids of calls are unique within the run, over all starts.
2. A request without an answer is repeated until it has one or the loop is stopped. `ErrNoLoop` and `ErrLost` are no answers:
   the next holder may still be reading the journal. When a loop has got nothing else for 15 minutes, the worker ends it
   without a report and frees its place. The run has then ended.
3. After `ErrOldStart` the loop ends at once and reports nothing. It also gives up its other requests that still wait.

   On the wire the package `server` gives each of the three errors a code of its own. A gap is no error, see rule 5:

   | Error | Code | What the worker does |
   | --- | --- | --- |
   | `ErrOldStart` | `failed_precondition` | Ends the loop, as above |
   | `ErrNoLoop` | `unavailable` | Sends the same request again, to the same copy |
   | `ErrLost` | `aborted` | Sends the same request again, to the holder of the run |

4. Batches are sent one at a time. A batch holds every result that the loop has got, or names the calls that it leaves out in
   `open_call_ids`. When one is sent while a call waits or runs, it names that call. A batch that breaks this rule counts as
   lost and ends the attempt.
5. A batch is stored when the number in the answer (`accepted_sequence`) is not below its own. When it is below, the worker sends
   the batch after that number and then the others, or says `dropped_before` when it no longer has that batch. Sending the same
   batch behind the gap again does not help. A batch that is sent again names in `open_call_ids` also the calls whose results came
   after it was made, because it does not hold them (rule 4). After a lost batch every batch says `dropped_before` until one is
   stored.
6. After `stop` the loop ends: it waits for the answers to the calls it has sent, which come at once, mirrors what it still
   has and reports its end. No loop reports its end before it has mirrored what it did.
7. At most one loop of a run runs. `Start`, `Stop` and `Running` do what `port.ExternalLoop` says. A loop runs until its end
   was acknowledged. An empty answer of `Running` states that no loop of the run runs anywhere: a worker that lost its
   memory, or cannot reach the machine that may have the loop, gives an error.
8. The SDK's own tools stay off.

A worker proves this with the kit in [`conformance/kits/external`](../../conformance/README.md).

## The connection

The loop uses the first model of the manifest and never another one. `Definitions.Stopped` is asked before every start and
every call, so the off switch of a provider acts at the next call. No connection of a subscription may be opened before
that switch, and the one-step move to an API key, work on the host's side (MT14).

## Not built

Tool calls of a script in the sandbox are to come in through the same request, at most 200 for each script. They are
refused with `engine.ErrNotBuilt` until the journal has a form for them:
[proposal FX-29-2](../notes/proposal-FX-29-2.md).
