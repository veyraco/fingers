#!/usr/bin/env python3
"""Checks the model-facing texts of conformance/texts/ against their index.

    python3 conformance/texts/check.py           prove that index.json and the text files agree
                                                 (used by CI)
    python3 conformance/texts/check.py --write   compute the size and SHA-256 of new entries and
                                                 of the texts in engine/

The texts that have a source were read by a program out of the TypeScript code Fingers started
from. That code is not in this repository, so nobody can read them again: size and SHA-256 in the
index are what holds their bytes. --write therefore never adopts other bytes for such a text. A
text in engine/ has no source ("source": null): it names the decision that fixed its wording.

README.md beside this file describes the format. Standard library only.
"""

import hashlib
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
INDEX = os.path.join(HERE, "index.json")

# The files of this folder that are no texts. A Go file belongs to the package that embeds them.
NO_TEXTS = ("index.json", "README.md", "check.py")

FIELDS = {"file", "source", "decision", "kind", "users", "note", "bytes", "sha256"}
SOURCE = re.compile(r"PI v1\.6\.0: \S+|scenario [a-z]+/[a-z0-9-]+|Fingers, kept only here")
PLACEHOLDER = re.compile(r"\{\{([a-z0-9_]+)\}\}")


def origin_problems(entry):
    """A text has a source, or it lies in engine/ and names a decision; never both."""
    source = entry.get("source")
    in_engine = entry["file"].startswith("engine/")
    if source is None:
        if not in_engine:
            yield "has no source and is not under engine/"
        decision = entry.get("decision")
        if not isinstance(decision, str) or not decision:
            yield "has no source and names no decision"
        return
    if in_engine:
        yield "is under engine/, so it cannot have a source"
    if "decision" in entry:
        yield "has a source, so it cannot have the field decision"
    if not SOURCE.fullmatch(source):
        yield "the format has no source %r" % source


def content_problems(entry, data, described):
    """The bytes are UTF-8 text with line feeds, and every {{name}} in them is described."""
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError:
        yield "is not UTF-8"
        return
    if "\r" in text or text.startswith("\ufeff"):
        yield "holds a carriage return or a byte order mark"
    if entry.get("kind") == "schema":
        try:
            json.loads(text)
        except ValueError as e:
            yield "is not JSON: %s" % e
        return
    for used in sorted(set(PLACEHOLDER.findall(text)) - described):
        yield "placeholder %s is not described" % used
    rest = PLACEHOLDER.sub("", text)
    if "{{" in rest or "}}" in rest:
        yield "the text itself holds '{{' or '}}'"


def main():
    if sys.argv[1:] not in ([], ["--write"]):
        print("usage: check.py [--write]", file=sys.stderr)
        return 2
    write = sys.argv[1:] == ["--write"]
    with open(INDEX, encoding="utf-8") as f:
        index = json.load(f)
    described = set(index["constants"]) | set(index["runtime"])
    problems = []
    listed = set()

    for entry in index["texts"]:
        name = entry["file"]
        found = []
        if name in listed:
            found.append("listed twice")
        listed.add(name)
        for field in sorted(set(entry) - FIELDS):
            found.append("the format has no field %s" % field)
        found += origin_problems(entry)
        try:
            with open(os.path.join(HERE, name), "rb") as f:
                data = f.read()
        except OSError as e:
            problems += ["%s: %s" % (name, p) for p in found + [e.strerror]]
            continue
        found += content_problems(entry, data, described)
        actual = {"bytes": len(data), "sha256": hashlib.sha256(data).hexdigest()}
        if write and (entry.get("source") is None or "sha256" not in entry):
            entry.update(actual)
        elif any(entry.get(field) != value for field, value in actual.items()):
            found.append("bytes or sha256 differ from index.json")
        problems += ["%s: %s" % (name, p) for p in found]

    on_disk = set()
    for folder, _, files in os.walk(HERE):
        for file in files:
            name = os.path.relpath(os.path.join(folder, file), HERE).replace(os.sep, "/")
            if name not in NO_TEXTS and not name.endswith(".go"):
                on_disk.add(name)
    problems += ["%s: not listed in index.json" % name for name in sorted(on_disk - listed)]

    for p in problems:
        print("texts: " + p, file=sys.stderr)
    if problems:
        print("texts: FAILED (%d problems)" % len(problems))
        return 1
    if write:
        with open(INDEX, "w", encoding="utf-8") as f:
            json.dump(index, f, indent=1, ensure_ascii=False)
            f.write("\n")
    print("texts: ok (%d files)" % len(listed))
    return 0


if __name__ == "__main__":
    sys.exit(main())
