# Proposal FX-23-2: DV-62 to DV-65, pictures, the environment of a command, and what a search reads

**Status: accepted (GR681, GR682).** Applied by FX-47, and `read` now also checks the pixels of a picture. `--env` is not
built. Contract file touched: `conformance/DEVIATIONS.md`. The code of FX-23 already works this way.
Two vectors of `conformance/tools/read.json` name DV-62 and DV-63; nothing in this pull request changes the file with
the entries.

## The entries

```md
## DV-62

**A picture is sent as it is, or not at all.** Decision: the ruling for FX-23, `docs/port/MAP.md` section 7 point 6.

- Legacy (`packages/coding-agent/src/core/tools/read.ts`, `src/utils/image-resize.ts`): a picture over 2000 pixels or
  over the byte limit was made smaller, and the text gave the factor for coordinates.
- Engine: `read` never changes a picture. One within `limits.maxImageBytes` is sent byte for byte. For a larger one the
  text is `read/image_note_failed.txt` with the message
  `[Image omitted: could not be resized below the inline image size limit.]`, which the old code used when it could not
  make the picture small enough, and `truncated` is true.
- Unchanged: which files count as pictures, and the text of a picture that is sent.
- Corpus: the vector `image-resized` of `conformance/tools/read.json` holds the engine's result.

## DV-63

**A BMP is not sent.** Decision: the ruling for FX-23.

- Legacy (`packages/coding-agent/src/core/tools/read.ts`): a BMP was converted to PNG.
- Engine: `read` recognises a BMP and answers `read/image_note_failed.txt` with the message
  `[Image omitted: could not be converted to a supported inline image format.]`, which the old code used when the
  conversion failed. The status is `ok`, and `details` has the hash and the size of the file.
- Corpus: the vector `image-bmp` of `conformance/tools/read.json` holds the engine's result.

## DV-64

**A command sees only a fixed list of variables.** Decision: FX-23, whose entry asks for an allow list.

- Legacy (`packages/coding-agent/src/utils/shell.ts`): a command got the whole environment of the program, without the
  variables of the session and without `BASH_ENV` and `ENV`.
- Engine: a command gets `HOME`, `LANG`, `LANGUAGE`, `LOGNAME`, `PATH`, `SHELL`, `TERM`, `TMPDIR`, `TZ`, `USER` and
  every variable that begins with `LC_`, as the host has them, and `PWD` with its working folder. Nothing else.
- Reason: the environment of the host can hold keys, and a command is written by a model. The list alone is not enough:
  on Linux a command of the same user can read `/proc/$PPID/environ`. So `fingers-toolhost` makes itself not dumpable
  when it starts, and the kernel then refuses that. **It does not help when the host runs as root, so the host must not
  be started with secrets in its environment.**
- Corpus: no vector depends on another variable.

## DV-65

**A search depends on the project alone, and its answer has one order.** Decision: FX-23, `docs/port/MAP.md` section 3.6.

- Legacy (`packages/coding-agent/src/core/tools/grep.ts`, `find.ts`): `rg` and `fd` also read the ignore file that the
  Git settings of the user name, and `fd` its own ignore file in the home folder. Both searched with several threads,
  so the order of the files, and which results a limit cut off, changed from call to call.
- Engine: neither file is read. One thread goes through the folders in the order of their names, so equal searches give
  equal answers. A file or folder that is closed with `--protect` is left out, and so is a folder whose ignore file is
  a pipe or a device.
- Unchanged: `.gitignore`, `.git/info/exclude`, `.ignore`, `.rgignore` and `.fdignore` count as before, those of the
  folders above included.
- Corpus: the vectors with `order` allow any order of the files, so they hold for both.
```

What happens to a BMP, in one sentence: `read` says that the picture could not be converted and sends no picture, so the
model knows that the file is there and can convert it with a command.

## The byte limit of a picture

The limit was checked against the documentation of the two launch providers on 2026-12-22.

| Provider | What its documentation says | Read at |
| --- | --- | --- |
| Claude API | 10 MB of base64 for each picture, and 5 MB when the model is used through Amazon Bedrock. At most 8000 x 8000 pixels, and fewer when a request has more than 20 pictures. JPEG, PNG, GIF and WebP | `platform.claude.com/docs/en/build-with-claude/vision` |
| Hetzner Inference API | 32 MiB for a whole request. No limit for one picture, no largest number of pixels and no list of formats are documented. Pictures are sent as base64 | `docs.hetzner.com/ai/inference-api/api-usage/limits` |

The usual `limits.maxImageBytes` of 3,750,000 bytes is 5,000,000 characters of base64, so it fits both, and Bedrock too.
No other value is proposed. The largest value of the protocol, 4,500,000 bytes, is 6,000,000 characters: a client that
raises the limit must not do it for Bedrock.

**Open:** nothing checks the number of pixels. A picture over 8000 pixels on one side can be small in bytes; it passes
here, and the Claude API refuses the request. The dialect or the tool has to catch it. That needs a decision, because the tool does
not know the provider.

## A wish for later

A project may need one more variable in its commands, for example `JAVA_HOME`. A repeated argument `--env <name>` of
`fingers-toolhost`, set by whoever starts the host like `--protect`, would allow it without opening the whole
environment. It is not built.

## Who is affected

The model, which gets no picture for a large file or a BMP and is told so. People whose commands rely on variables
outside the list.

## If it is refused

- DV-62, DV-63: the tools need libraries that decode and write pictures. They read bytes that anybody can write.
- DV-64: one line in `tools/bash.rs` passes everything.
- DV-65: `git_global(true)` in `tools/walk.rs` reads the settings of Git again.
