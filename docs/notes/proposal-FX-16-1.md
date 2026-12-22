# Proposal FX-16-1: texts for two notices

**Status: proposed.** Files touched: `conformance/texts/engine/`, `conformance/texts/index.json`. Nothing in the pull
request of FX-16 changes them.

## What is missing

A run tells the model three things by appending a notice (`dialect.BlockNotice`): a limit is near, the memory was late,
the sandbox was replaced. Only the first has a text, `engine/limit_notice.txt` (DV-03). A text that the model sees is a
data file (GR631), so FX-16 did not write the other two into its code.

## The texts

`engine/memory_late.txt`, sent when the memory core did not arrive in time and the run started without it (FG25):

```text
Notice: the memory for this job did not arrive in time, so this run started without it. Do not assume that you know earlier decisions. Look them up if you have a tool for it, or say what you could not check.
```

`engine/sandbox_replaced.txt`, sent when a new sandbox took the place of the one the run had:

```text
Notice: the sandbox was replaced. Processes that were running are gone, and files may be older than you expect. Check the files you need before you go on.
```

Both have no placeholder and no line feed at the end. In `index.json` each gets an entry like the one of
`engine/limit_notice.txt`: no `source`, users `["engine"]`, its size and its hash.

## What follows

With the files in place, `prompt` gets two functions of one line each beside `LimitNotice`. The job that sends the
notices can add them.

## Who is affected

Every model that gets one of the notices. No recorded vector holds them.

## If it is refused

Other words do as well. Without any text the run cannot send these two notices.
