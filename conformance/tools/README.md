# Vectors for the file and shell tools

What the seven tools of the old TypeScript code answered: for a small file tree and the arguments of a call, the exact
text the model gets. The Rust tools must give the same text.

| File | Holds | Vectors |
| --- | --- | --- |
| `read.json`, `write.json`, `edit.json`, `bash.json`, `grep.json`, `find.json`, `ls.json` | Whole calls | 269 |
| `truncate.json` | The cuts at 2,000 lines or 50 KiB, and the sizes in the notices | 36 |
| `output.json` | Shell output that arrives in pieces | 16 |
| `ansi.json` | Terminal codes: a text without them, and where a piece can be cut | 16 |
| `paths.json` | The file that a path in a call means | 23 |
| `policy.json` | Which paths a managed run may not touch | 38 |

`legacy` in the head of a file names the code and the tests that the vectors come from. `about` says what a vector is
for. `expect` is a recording: nobody edits it by hand. The old code can no longer be asked, so a new vector is written by
hand from the rule it protects, and `about` says so.

A vector where the port differs on purpose has `deviation`, the id of the deviation. Then `expect` holds what the port
must do and is written by hand, and `legacy` holds the old answer. The ten
vectors of `grep.json` whose names start with `grouped-` have DV-06: they hold the form that writes the path of a file
once. Vectors of `grep.json`, `find.json` and `ls.json` that show a cursor or its notices have DV-74; a `grouped-` one keeps
DV-06 alone. All others hold the form with the path on every line, which the port writes too. `link-to-nothing` of `policy.json`
has DV-70: `expect` holds what `rpc` answers before it asks a person, and `legacy` what the policy of the tool host still
answers, because the tool refuses the link when it opens the file.

## Texts

A text is a JSON string. A long one may be written in parts, in every folder of this corpus:

| Form | Means |
| --- | --- |
| `{"$text": [part, ...]}` | The parts joined |
| `"abc"` | A part that stands for itself |
| `{"repeat": "x", "times": 500}` | `x` 500 times |
| `{"count": "line {n}\n", "from": 1, "to": 2000}` | The text once for each number, with `{n}` replaced |
| `{"$base64": "..."}` | Bytes that are not UTF-8 |

Compare the joined text, not its form.

## The place

Every call runs in `/workspace`. Names in a tree are relative to it; a name that starts with `/outside/` lies beside
it, and `/outside/home` is the home folder. A test puts both below folders of its own and replaces the two names in the
arguments and in the results. The folder must not lie inside a Git repository, because grep and find look for one
upwards.

| Value in `tree` | Means |
| --- | --- |
| text | A file |
| `null`, name ends with `/` | A folder |
| `{"symlink": "a.txt"}` | A symbolic link |
| `{"content": "x", "mode": "000"}` | A file with these permissions; `{"mode": "000"}` for a folder. A test that runs as root must skip it |
| `{"from": 1, "to": 9, "content": ""}` | One file for each number, `{n}` in the name replaced |

## The answer of a call

| Field | Means |
| --- | --- |
| `prepared` | The arguments after the tool repaired them; only when they changed |
| `is_error`, `text` | What the model gets |
| `details` | What the user interface gets. The cut text itself is left out of `truncation` |
| `full_output` | The file with the whole output. Its random path is `<full-output>` in `text` |
| `image` | Type of an image, and whether its bytes are those of the file |
| `changes` | Files that the call changed, `null` for one that is gone |

`order` says what is free, because ripgrep and fd search with several threads:

| `order` | Compare |
| --- | --- |
| `files` | The lines of one file keep their order; the files are sorted by path |
| `lines` | All lines sorted |
| `any` | A limit cuts the list at random: only the number of `lines` and the `notice` |

## Things that surprise

- `ls` sorts like a dictionary of the ICU library, not by bytes: see `sorted-like-a-dictionary` in `ls.json`.
- `grep` follows `.gitignore` only inside a Git repository, `find` always. A `glob` for grep wins over both.
- `read` counts the empty text after the last line feed as a line, the truncation does not.
- `bash` reports the size of a long last line that has ended as `0B` (`long-last-line`).
- The stripping of terminal codes leaves a part of an unfinished link (`unfinished-link` in `ansi.json`).

These are the old behaviour, and the port keeps them unless a deviation says otherwise.

## Not recorded

The time a command took, the message a shell itself prints, the bytes of an image that was made smaller, and which
files a limit of `find` cuts off. None of them is the same twice.
