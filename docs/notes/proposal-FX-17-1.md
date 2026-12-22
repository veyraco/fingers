# Proposal FX-17-1: two texts of tool calls

For the owner of `conformance/texts/`.

## 1. A home for the note on an earlier change

When an attempt changes a target that an earlier attempt of the order already changed inside the platform, with
other arguments, the model gets the result of the earlier change and a note (FG58). No text of the index says it.
The note is a data file of the package until it has a home, `toolcall/earlier_change.txt`:

> [Note: an earlier attempt at this job already used {{name}} on "{{target}}", with other arguments. The result above
> is the result of that change. This call was not executed. If your change is still needed, make the call again.]

Asked for: `engine/earlier_change.txt` with these bytes (one line, no line feed at the end) and the places `name` and
`target`. `toolcall/message.go` then reads it with `texts.Get`, and the file in `toolcall/` goes.

## 2. The cap on the number of values

DV-21 has two caps and one text, `engine/arguments_too_large.txt`, which names bytes. For arguments with too many
values but few bytes it says, for example, "140,000 bytes; the limit is 524,288 bytes". The model cannot see from it
what to change, though "Send smaller arguments" is still right.

Asked for: a second text for this case, `engine/arguments_too_many_values.txt`:

> Tool call "{{name}}" was not executed: its arguments hold too many values ({{values}}; the limit is {{limit}}). Send
> smaller arguments.
