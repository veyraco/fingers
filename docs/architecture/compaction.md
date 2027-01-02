# Compaction and saving tokens

How the conversation of a run stays inside the window of its model, and how it stays small before that. The rules that
decide are pure functions in `engine/compact/policy` (FX-20). `engine/compact/control` is the engine's `ContextControl`:
it asks the model, writes the journal and has the request built again. Numbers:
[limits-and-clock.md](limits-and-clock.md). Decisions: FG20, FG21, FG26, FG46, S-099, GR608, GR645, GR658, GR659, GR672.

## Before each model step

1. **Estimate.** The last usage that the provider reported, and the new text by its length. This reads nothing, and in
   most turns it is all that happens. Without a usage the whole request is estimated.
2. **Look.** Above the point where something may have to be done, the conversation is read from the journal. Old results
   become notes when the `Saver` of the run says so. The next look comes when the context has grown by a small part of
   the threshold.
3. **Compact.** Above the threshold of the model record, the older turns become a summary.

A compaction that fails here changes nothing: the request still fits the window. It is reported, and tried again after
the same growth.

## When the provider says that the conversation is too long

An error, `StopWindow`, and a finished answer that shows it are the same case. The run makes one compaction and asks the
step again. When the request is still too long after a compaction was written, the attempt ends. After an answer that was
cut short because the window was nearly full, one compaction is made too.

A provider that does not answer does not end the attempt (RC74, U81):

1. While it is busy or down, the compaction is tried again for five minutes, as long as the run may act.
2. Then the run goes on to the next model of its manifest, which makes the compaction, with five minutes of its own. When
   the provider is switched off, the route moved without a usable pool record or the connection is gone, this happens at
   once. With a usable record the same model is built again for the pool and asked at once; the third move counts as busy.
   The run stays on the next model after the compaction, because the one before it has just failed.
3. After the last model the step is asked once more as it is. It meets the outage as any step does: the engine tries it for
   its own time (`Config.RetryFor`) and then parks the run.
4. When a provider answers again in that time, it says once more that the conversation is too long. No compaction was
   written, so all of this begins again at step 1, at most three times in a turn with the first one (a guess). When the
   step is refused after the third time too, the run parks. Which reason it gets follows from what the compaction found at
   the last of these times:
   - A model failed in passing: it was busy or down, its answer broke, or its route moved three times. The run parks with
     `ParkProviderDown` (6), so that it is tried again by the clock. When the provider named a time (a busy answer with
     `RetryAfter`), the park is due then, within the bounds that [limits-and-clock.md](limits-and-clock.md) states; the
     earliest of the named times counts. This holds also when another model of the run cannot make the summary at all: time
     can help, so the run does not give up at that model but parks too. The compaction tells the engine with
     `engine.SummaryPassed` in `met` of `OnModelError`.
   - Else it parks with `ParkConversationTooLong` (22): the providers are switched off or gone, and waiting alone does not
     help. The park names no due time, and whatever gives parked runs a place again by itself leaves such a run alone. A
     person steers it, ends it or has the work done with another model.

   A run that goes on counts the three times anew and asks for the summary again.

When the account is used up, the credential is refused or the model is not known, no next model is asked and nothing is tried
again. The run parks at once with `ParkModelConnection`, and the note says what a person has to put right. For a used-up plan,
or an account with a reset time, the park of a job has a due time instead: the run is looked at again then, and a person may
wake it before. The compaction hands the error to the engine, so this does not depend on what the next step would meet.

This is about the run's own model. When the cheaper model of `Levers.Route` meets one of the three errors, the run does not park:
its own model writes the summary, on the connection that was chosen for the run. The cheaper model is not asked again in this
run, and the report of the compaction names the error (`Report.RouteErr`). The copy keeps this in memory: when another copy takes
the run over, it asks the cheaper model once more.

A route of the cheaper model that moves with a usable pool record is followed inside the question for the summary: that model is
built for the pool and asked at once. At the third move the report names the error (`RouteErr`) and the own model writes the
summary. The run does not wait for the cheaper model.

Two things end a compaction at once, with an error and without a question to a model:

- No answer came since the last one, so there is nothing new to summarize.
- The cut is empty: what always stays fills the threshold (GR659).

When the provider has already refused the request as too long, such an end is also the end of the attempt, at that first
refusal: waiting would change nothing. It does not park, because a parked run would come back to the same request for ever.

## One compaction

1. **Cut** (`policy.PlanCut`). The newest part stays word for word. The journal names whole turns, so the cut moves back
   to the start of a turn. Turn 0 is what was said before the job: a cut inside of it takes all of it and no word of the job.
2. **Facts from code.** The open points are those of the last check of the result: the engine reads the newest message that
   told the run that something is missing, or takes them from the entry before. Before the first check there are none. The
   plan comes from the function `Deps.Plan`, when whoever starts the engine sets one. An empty plan is none. After an error,
   or 10 seconds without an answer, the summary is made without it and `Report.PlanErr` says why: a compaction that is needed
   never waits for a text. The changes, each with its key, come from the change rows of the run. The files come from the
   calls of the older turns.
3. **Summary.** One model step, asked by the task of the run. No lock is held and no other run waits. After a stop none
   starts, and a stop ends the wait for one (DV-02). Before each question, also before each further try, an emergency stop
   and the rights of the run are asked (AD21, RC93). After anything but a yes nothing more is asked, of no model, and nothing of the
   compaction is written, also when a summary has just come. A question that is out already goes to its end. The run parks with
   the reason of the no, and when it goes on, a compaction that is still needed begins anew.
4. **Journal.** The `compacted` entry has the summary and the facts, each in a field of its own. It also has one record for
   each model call that was made for this summary, with its connection, its model and its usage, also for a call that broke
   off. Their tokens count in the totals of the run, and they are no turns. Nothing is billed from them (MT19).
5. **Request.** It is built from the journal, as another copy would build it. The prefix, the memory core and the
   kept turns keep their bytes. So does the order: a summary never stands for it, and it stays in front of the summary word
   for word.

A summary that is not whole, that is empty or that calls a tool replaces nothing (DV-53). When the provider has already
refused the request as too long, the attempt ends then too.

### Who writes the summary

| Case | Request |
| --- | --- |
| A `Saver` names a cheaper model, and the manifest of the run names it too | A request of its own with the older turns as a text, without tools and without cache marks |
| The run's own model, and the question fits the window | The request of the turn with the question at its end. The provider reads all before it from its cache (TS5) |
| The conversation was too long, or the case above failed | A request of its own to the run's own model |

A model that the manifest does not name never gets the text of a run.

### What the model reads afterwards

`facts.Summary` writes the summary and behind it, in this order: the files read and changed, the plan, the open points,
which are named as those of the last check, and the changes made. A run and the export of its journal use this one function, so both show the same text (GR658). The
model gets only the newest lines when there are very many changes, and equal ones in one line; the journal entry has every change with its
key.

### The compaction in an exported session

The export of a journal (`session.FromJournal`, `FromRunRecord`, `Exporter`) writes a `compaction` entry of the session format,
version 3, with `summary`, `firstKeptEntryId`, `details` and `systemMessage`. One member is added to the format:

- `orderMessage` is the order of the run, word for word and with its pictures, as the user message that stands earlier in the
  file: `role`, `content`, `timestamp`. It is there when the order is not among the turns that stayed, and then in every later
  compaction too. An order among the turns that stayed is not written twice.

`session.Project` puts it between the system text and the summary, so a model that goes on with the session reads the same as the
run did: system text, order, summary, kept turns. A reader that does not know the member passes over it. A compaction without
it is read as before.

## Pictures

A request of the `anthropic_messages` family holds 20 pictures without harm. With more of them the oldest pictures of tool
results give way to the line that stands for an omitted picture: of n pictures in the conversation, 10 for each started ten
above 20. That number follows from the journal alone, so every copy builds the same request, and the cached start of the
request changes at every tenth picture only. Pictures of the order and of people stay. A model that takes no pictures gets
none anyway. The first request to the next model of the manifest already follows this rule. The host hears of it: a
`control.Report` with the action `PicturesLeftOut` says how many pictures were newly left out. It is no compaction, costs
nothing, and the journal has no entry of it.

Before the provider has counted a request, a picture is estimated as 1,400 tokens, never by the length of its bytes.

## The model of a run changes

The journal holds the conversation in no request form. After `SwitchConnection` the request is written anew for the
family of the other model (FG46). This happens between two model steps, never inside one. When the engine moves
the run because a model does not answer, `BeforeStep` looks at the new request before it is sent: pictures may have to give
way, and a conversation that is too long for the next model is compacted first. A run stays on a backup until a compaction
(WI35): then its cache is lost anyway, and it goes back to the first model of its manifest if the context fits there. The compaction for which it has just left a model that did not answer does not take it back; the next one does.

## The levers

`control.Levers` switches each one. Each is judged by billed input, writes to the cache included.

`control.Deps.Levers` answers for a run on one model. It is given the `control.Setup` that `Deps.Saver` gets: the run with
its manifest (`Setup.Run.Manifest`, the reference and the document), the connection and the record of the model. So one
copy can serve runs with different switches. Without the function every lever is on.

The copy keeps the answer for one run and one pair of connection and model record. When the pair changes (the run moves to
another model of its manifest, or the record is another one), the function is asked again and nothing of the earlier answer
holds. What was already done stays: a shortened result is in the journal so, and notes that `Prune` made are kept, also when
the new answer has `Prune` off. Notes are in no journal: a request built anew for another model has the whole results.
The copy keeps the notes, and they stand in the request again only when it builds the request itself with them: at once
when its first look at a request already reads the conversation (the request has then reached the threshold, or half of
it with `Prune`), and else with a compaction, after `Prune` makes new notes, or when pictures are left out before a
step. A copy that takes the run over asks for itself.

| Lever | What it does |
| --- | --- |
| `Results` | The `Saver` may shorten a result before it is recorded. It learns the place of the whole text only from the tools of the tool host, and only when the run has the tool `read` to open it. Without a place nothing is cut (GR659) |
| `CompactJSON` | A JSON result of another tool loses the white space between its values. Numbers and texts keep their bytes |
| `Prune` | Old results become notes from half of the threshold on. The result of a call that changed something, or may have, never does, because the note invites the model to call again, except a result that a newer one replaces, see below. `bash` counts as such a call |
| `Continue` | The summary goes on from the cached request |
| `Route` | A cheaper model may write the summary |
| `Learn` | The estimate follows the counts that the provider reports |

The bytes per token are learned per organization and model, and nothing is shared between organizations. A request that
holds a picture teaches nothing: a provider counts a picture by its points, not by its bytes. The counter
of an organization goes some time after its last run on the copy (GR608). `Learn` off: the run teaches the counter
nothing; the counter is the organization's, so its estimates still follow what other runs taught under that model.

**Results that replace each other** (FX-80). A gateway may name a key with a result (`port.ToolResult.Replaces`), for
example the views of one browser. Of the results of a run with one key the newest successful one stays whole. Each older
one becomes one line at the next pruning, however recent or small it is, also when its call changed something: its note
says that a newer result replaces it and asks for no new call. A pruning starts as before, from half of the threshold
on and when the batch is worth it, so until then the history is not touched and the cache of the provider holds. A
result that failed replaces nothing. A result that holds only the change since an earlier one must name no key, because
what it builds on would be cut. The key is in the journal; the model does not see it.

The notes of `Prune` are not in the journal, which keeps the whole results. A copy that takes the run over starts with
the whole results and may prune them again.
