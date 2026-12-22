# Proposal FX-23-4: `edit` refuses a file that is not UTF-8

**Status: proposed.** Asked for by the ruling GR678. Contract file touched: `conformance/DEVIATIONS.md`. The code of FX-23
already works this way. The entry needs an id: DV-62 to DV-65 are used, and DV-66 is suggested.

## The entry

```md
## DV-66

**`edit` refuses a file that is not UTF-8.** Decision: the ruling on proposal FX-23-4.

- Legacy (`packages/coding-agent/src/core/tools/edit.ts`): the file was read as text and written back. Every byte that
  is not UTF-8 became U+FFFD, in the whole file and also far from the edit, and the answer said that the edit succeeded.
- Engine: `edit` changes nothing and answers with the status `error` and the text
  `Could not edit file: {{path}}. The file is not valid UTF-8 text. The file was not changed.`
- Unchanged: files that are UTF-8, with or without a byte order mark. `read` and `grep` still show such a byte as U+FFFD.
- Corpus: no vector edits a file that is not UTF-8.
```

## Where

`NOT_UTF8` in `tools/crates/fingers-tools/src/tools/edit.rs`. The test is
`an_edit_of_a_file_that_is_not_utf8_changes_nothing` in `tools/tests.rs`.

## Who is affected

The model, when it edits a file in an old encoding such as Latin-1. It is told why, and can use a command instead.

## If it is refused

`String::from_utf8_lossy` in the place of the check brings the old behaviour back, with the damage. Another wording means
changing the constant.
