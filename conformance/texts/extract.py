#!/usr/bin/env python3
"""Extracts and checks the model-facing texts of conformance/texts/.

    python3 conformance/texts/extract.py --check   prove that index.json, the text files and the
                                                   frozen legacy source agree (used by CI)
    python3 conformance/texts/extract.py --write   extract every text again and rewrite the files
                                                   and the computed fields of index.json

index.json is both the list of the texts and the instruction to extract each of them: a text is
one string literal (or several, joined) of the frozen TypeScript tree, named by file and line.
This script reads the literal as source text, decodes its escapes and writes the bytes. It runs
no TypeScript. README.md beside this file describes the format.

A text that the legacy tree does not have (the folder engine/) has an entry with "source": null
and a decision code. Its file is its only source: --check compares the file with the size and
SHA-256 of the index and proves that every placeholder in it is described; --write never
rewrites the file, it only computes the two fields.

When the frozen tree is removed from the repository, --check still proves that every file has
the bytes index.json records.

Standard library only.
"""

import hashlib
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(HERE))
INDEX = os.path.join(HERE, "index.json")

SIMPLE_ESCAPES = {
    "n": "\n",
    "t": "\t",
    "r": "\r",
    "\\": "\\",
    '"': '"',
    "'": "'",
    "`": "`",
    "$": "$",
    "0": "\0",
}


# The fields of an entry that name a place in the legacy tree. An entry without a source has none.
LEGACY_FIELDS = ("line", "endLine", "after", "parts", "join", "placeholders", "kind")

PLACEHOLDER = re.compile(r"\{\{([a-z0-9_]+)\}\}")


class Problem(Exception):
    pass


def new_text_problems(entry, data, placeholder_names):
    """A text without a legacy source: the entry names the decision that fixed the wording and no
    place in the legacy tree, the file lies in engine/, and every {{name}} in it is described."""
    problems = []
    decision = entry.get("decision")
    if not isinstance(decision, str) or not decision:
        problems.append("has no legacy source and names no decision")
    if not entry["file"].startswith("engine/"):
        problems.append("has no legacy source and is not under engine/")
    for field in LEGACY_FIELDS:
        if field in entry:
            problems.append("has no legacy source, so it cannot have the field %s" % field)
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError:
        return problems + ["is not UTF-8"]
    for used in sorted(set(PLACEHOLDER.findall(text))):
        if used not in placeholder_names:
            problems.append("placeholder %s is not described" % used)
    rest = PLACEHOLDER.sub("", text)
    if "{{" in rest or "}}" in rest:
        problems.append("the text itself holds '{{' or '}}'")
    if "\r" in text or text.startswith("\ufeff"):
        problems.append("holds a carriage return or a byte order mark")
    return problems


def read_expression(text, pos):
    """Returns the text of a ${...} expression that starts at pos (after the brace) and the
    position after its closing brace. Quotes inside the expression are honoured; a nested
    template literal is refused, because its bytes cannot be read without evaluating it."""
    depth = 1
    start = pos
    quote = None
    while pos < len(text):
        c = text[pos]
        if quote:
            if c == "\\":
                pos += 1
            elif c == quote:
                quote = None
        elif c in "\"'":
            quote = c
        elif c == "`":
            raise Problem("nested template literal in an expression")
        elif c == "{":
            depth += 1
        elif c == "}":
            depth -= 1
            if depth == 0:
                return text[start:pos], pos + 1
        pos += 1
    raise Problem("expression is not closed")


def read_literal(text, pos, names):
    """Decodes the JavaScript string or template literal that starts at pos. names maps the
    text of each ${...} expression to the placeholder that stands for it. Returns the decoded
    text and the position after the closing quote."""
    quote = text[pos]
    if quote not in "\"'`":
        raise Problem("no string literal at the position")
    out = []
    pos += 1
    while True:
        if pos >= len(text):
            raise Problem("literal is not closed")
        c = text[pos]
        if c == quote:
            return "".join(out), pos + 1
        if c == "\\":
            e = text[pos + 1]
            if e in SIMPLE_ESCAPES:
                out.append(SIMPLE_ESCAPES[e])
                pos += 2
            elif e == "u" and text[pos + 2] == "{":
                end = text.index("}", pos)
                out.append(chr(int(text[pos + 3 : end], 16)))
                pos = end + 1
            elif e == "u":
                out.append(chr(int(text[pos + 2 : pos + 6], 16)))
                pos += 6
            elif e == "\n":
                pos += 2
            else:
                raise Problem("escape \\%s is not handled" % e)
            continue
        if quote == "`" and c == "$" and text[pos + 1 : pos + 2] == "{":
            expression, pos = read_expression(text, pos + 2)
            if expression not in names:
                raise Problem("no placeholder is named for ${%s}" % expression)
            out.append("{{" + names[expression] + "}}")
            continue
        if c == "\n" and quote != "`":
            raise Problem("line ends inside a quoted literal")
        out.append(c)
        pos += 1


def line_start(text, line):
    """Offset of the first character of a 1-based line."""
    pos = 0
    for _ in range(line - 1):
        pos = text.index("\n", pos) + 1
    return pos


def extract_part(source_text, part, names):
    """One literal: on the given line, the first quote after the text 'after' (or the first
    quote of the line). Returns the decoded text and the line on which the literal ends."""
    start = line_start(source_text, part["line"])
    end_of_line = source_text.find("\n", start)
    if end_of_line < 0:
        end_of_line = len(source_text)
    pos = start
    after = part.get("after")
    if after:
        found = source_text.find(after, start, end_of_line)
        if found < 0:
            raise Problem("line %d does not hold %r" % (part["line"], after))
        pos = found + len(after)
    while pos < end_of_line and source_text[pos] not in "\"'`":
        pos += 1
    if pos >= end_of_line:
        raise Problem("line %d holds no string literal" % part["line"])
    value, after_literal = read_literal(source_text, pos, names)
    return value, source_text.count("\n", 0, after_literal - 1) + 1


def extract(entry, legacy_root):
    """The bytes of one text and the last source line it uses."""
    path = os.path.join(ROOT, legacy_root, entry["source"])
    with open(path, encoding="utf-8", newline="") as f:
        source_text = f.read()
    names = entry.get("placeholders", {})
    parts = entry.get("parts") or [{"line": entry["line"], "after": entry.get("after")}]
    values = []
    last = entry["line"]
    for part in parts:
        value, end = extract_part(source_text, part, names)
        values.append(value)
        last = max(last, end)
    text = entry.get("join", "").join(values)
    return text.encode("utf-8"), last


def schema_problems(entry, legacy_root):
    """A schema file is written by hand from the schema builder calls of the legacy source. The
    check proves what can be proved without running them: the file is JSON, and every
    description in it stands as a literal in the named source lines."""
    problems = []
    with open(os.path.join(HERE, entry["file"]), encoding="utf-8") as f:
        schema = json.load(f)
    path = os.path.join(ROOT, legacy_root, entry["source"])
    if not os.path.exists(path):
        return problems
    with open(path, encoding="utf-8", newline="") as f:
        lines = f.read().split("\n")
    region = "\n".join(lines[entry["line"] - 1 : entry["endLine"]])

    def walk(node):
        if isinstance(node, dict):
            for key, value in node.items():
                if key == "description" and isinstance(value, str):
                    if json.dumps(value, ensure_ascii=False) not in region:
                        problems.append("description %r is not in the source lines" % value)
                else:
                    walk(value)
        elif isinstance(node, list):
            for value in node:
                walk(value)

    walk(schema)
    return problems


def digest(data):
    return hashlib.sha256(data).hexdigest()


def main():
    mode = sys.argv[1] if len(sys.argv) == 2 else ""
    if mode not in ("--check", "--write"):
        print("usage: extract.py --check | --write", file=sys.stderr)
        return 2
    with open(INDEX, encoding="utf-8") as f:
        index = json.load(f)
    legacy_root = index["legacyRoot"]
    have_legacy = os.path.isdir(os.path.join(ROOT, legacy_root))
    problems = []
    seen = set()
    placeholder_names = set(index["constants"]) | set(index["runtime"])

    for entry in index["texts"]:
        name = entry["file"]
        if name in seen:
            problems.append("%s: listed twice" % name)
        seen.add(name)
        target = os.path.join(HERE, name)
        try:
            if entry.get("source") is None:
                with open(target, "rb") as f:
                    data = f.read()
                problems += [
                    "%s: %s" % (name, p) for p in new_text_problems(entry, data, placeholder_names)
                ]
            elif "decision" in entry:
                raise Problem("has a legacy source, so it cannot have the field decision")
            elif entry.get("kind") == "schema":
                with open(target, "rb") as f:
                    data = f.read()
                problems += ["%s: %s" % (name, p) for p in schema_problems(entry, legacy_root)]
            elif have_legacy:
                data, last = extract(entry, legacy_root)
                rest = data.decode("utf-8")
                for used in entry.get("placeholders", {}).values():
                    if used not in placeholder_names:
                        problems.append("%s: placeholder %s is not described" % (name, used))
                    rest = rest.replace("{{" + used + "}}", "")
                if "{{" in rest or "}}" in rest:
                    problems.append("%s: the text itself holds '{{' or '}}'" % name)
                if mode == "--write":
                    os.makedirs(os.path.dirname(target), exist_ok=True)
                    with open(target, "wb") as f:
                        f.write(data)
                    entry["endLine"] = last
                else:
                    with open(target, "rb") as f:
                        on_disk = f.read()
                    if on_disk != data:
                        problems.append("%s: differs from the legacy source" % name)
                    if entry.get("endLine") != last:
                        problems.append("%s: endLine is not %d" % (name, last))
            else:
                with open(target, "rb") as f:
                    data = f.read()
        except (Problem, OSError, ValueError, IndexError) as e:
            problems.append("%s: %s" % (name, e))
            continue
        if mode == "--write":
            entry["bytes"] = len(data)
            entry["sha256"] = digest(data)
        elif entry.get("bytes") != len(data) or entry.get("sha256") != digest(data):
            problems.append("%s: bytes or sha256 differ from index.json" % name)

    on_disk = set()
    for folder, _, files in os.walk(HERE):
        for file in files:
            rel = os.path.relpath(os.path.join(folder, file), HERE).replace(os.sep, "/")
            # A Go file is the package that embeds the texts, not a text.
            if rel not in ("index.json", "README.md", "extract.py") and not rel.endswith(".go"):
                on_disk.add(rel)
    for name in sorted(on_disk - seen):
        problems.append("%s: not listed in index.json" % name)

    if mode == "--write" and not problems:
        with open(INDEX, "w", encoding="utf-8") as f:
            json.dump(index, f, indent=1, ensure_ascii=False)
            f.write("\n")
    for p in problems:
        print("texts: " + p, file=sys.stderr)
    where = "against the legacy source" if have_legacy else "against index.json only"
    if problems:
        print("texts: FAILED (%d problems)" % len(problems))
        return 1
    print("texts: ok (%d files, %s)" % (len(seen), where))
    return 0


if __name__ == "__main__":
    sys.exit(main())
