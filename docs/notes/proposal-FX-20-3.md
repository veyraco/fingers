# Proposal FX-20-3: the public-repository check has to know `ee/LICENSE`

**Status: applied in the pull request of FX-20**, as its review asked. File touched: `ci/check-public.sh`, which FX-20
does not own. Without the change the `lint` job refuses `ee/LICENSE`.

## What was wrong

Two rules of this repository could not both hold:

- `ee/LICENSE` is a byte-identical copy of `legacy/ts/ee/LICENSE` and comes with the first file under `ee/` (GR629). The
  same script fails when `ee/` exists without it.
- The rule "e-mail address" of `ci/check-public.sh` refuses any address outside the example domains. The last line of the
  licence names the address for questions about the licence.

The legacy file passes because the rule leaves out `legacy/`, and the root `LICENSE` and `NOTICE` pass because they are
left out by name. `ee/LICENSE` did not exist when the list was written.

## The change

One more file in the list `in_tree`, and the comment above it:

```sh
# Every file outside the frozen TypeScript tree. LICENSE and NOTICE hold upstream's notice, and
# ee/LICENSE is a copy of a frozen file (check_licences compares the two).
in_tree=(. ':(exclude)legacy' ':(exclude)LICENSE' ':(exclude)NOTICE' ':(exclude)ee/LICENSE')
```

The rules on keys, passwords and tokens look at every file (`in_all`), so they still cover `ee/LICENSE`. So that the
exception cannot hide another text, `check_licences` reports a problem when `ee/LICENSE` differs from
`legacy/ts/ee/LICENSE`, as long as the frozen file is there.

## If it is refused

The licence text has to change, in both places, and that is a decision of the owner of the licence.
