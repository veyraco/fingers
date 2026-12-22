# The model step

**Status: contract only.** `dialect/api.go`, `dialect/stepwire` and `port.ModelStepper` exist; no request family does.
Decisions: FG7, FG17 to FG19, FG21, FG26, FG31, FG46, FG60, K7, NR13, RC29, RC74, GR76, FP2.

A model step is one call of `port.ModelStepper`. Between the engine and the provider there may be several hops. Only
the last one holds the key of the provider and makes the count of record.

## What the other side must do

1. **Leave the content alone.** The engine sends the content as finished bytes in the named sections of the family:
   `tools`, `system` where the family has one, `messages`. No hop parses, encodes again or reorders a section.
2. **Frame it once.** Call options (the provider's model name, the largest output, thinking, sampling) are not in the
   content. They travel beside it, and the last hop that owns them writes the request body around the sections with
   `dialect.Family.Frame`, which only concatenates. That hop may put one fragment of its own before the first system
   text. It may lower the largest output, and it may refuse the call.
3. **Keep a run on its way.** The engine chooses the first hop by the run id; the last one is chosen by the root order
   id. That keeps the provider's cache warm.
4. **Give the stream back unchanged**, then the usage: new input, cached input, cache write and output tokens, a mark
   when they are an estimate, and the state of the limits.
5. **Fail with a type.** Every error says whether a byte of the answer had been delivered.
6. **Never repeat a step.** The engine alone does, and only before the first byte of an answer.
7. **Stop when the stream is closed.** Closing it cancels the call at the provider; the call is still counted.

`dialect/stepwire` is the form of all this over HTTP/2: `POST /model/v1/step`, its headers, the usage trailer and the
error codes. Every side compiles against it, so there is one definition of each.

| Header or trailer | Content |
| --- | --- |
| `Veyra-Job-Handle` | Proof of the run's rights, opaque to the engine |
| `Veyra-Run`, `Veyra-Root-Order` | The ids that keep a run on its way |
| `Veyra-Call`, `Veyra-Try` | Together the id of the record of this call |
| `Veyra-Connection`, `Veyra-Model`, `Veyra-Family` | Which connection, which model alias, which request family |
| `Veyra-Class` | Always `run` for a run |
| `Veyra-Max-Output`, `Veyra-Options` | The call options |
| `Veyra-Sections` | Names and byte lengths of the sections: `tools=120,messages=4096` |
| `Veyra-Usage` (trailer) | Token counts and limits, as JSON |
| `Veyra-Error` (header, or trailer after the first byte) | The error, as JSON |

## Request families

A family is one wire format of model providers: `openai_chat` or `anthropic_messages`. The module `dialect` has no
requirement, so any program can import it alone. A family is a set of pure functions: the same input gives the same
bytes on every machine and in every release, because one changed byte empties the provider's cache.

- `EncodePrefix` turns the stable parts into fixed bytes, once per manifest.
- `EncodePiece` turns one neutral block into one finished piece of JSON.
- `Assemble` puts prefix and pieces in line. It copies nothing.
- `Frame` writes the request body around the sections.
- `NewReader` gives the reader of the answer.

Differences between providers of one family are data (`dialect.Switches`), never a branch on a name.

## Why an answer ended

The reader says it: end of turn, tool calls, largest output, the provider's time limit, refused, and so on
(`dialect.StopReason`). An answer cut by a limit is complete as text. A tool call it did not finish is dropped, and the
model is told to go on in smaller steps; the same request is not sent again. An answer that broke is thrown away.
