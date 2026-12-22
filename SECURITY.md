# Security policy

## Reporting a vulnerability

Please do not describe a vulnerability in a public issue, discussion or pull request.

Use **Report a vulnerability** on the Security tab of this repository. If the button is not there, open an
issue that asks for a private contact and says nothing about the problem itself.

Please include:

- what the problem is and what an attacker gains from it;
- the steps or a small program that shows it;
- the commit you tested.

## Scope

Fingers is being rewritten and has no release from `main` yet. Reports about the new Go and Rust code are
welcome at any time.

The TypeScript tree under `legacy/ts/` is frozen and gets no fixes. Do not run it on anything that matters.
A report about it still helps when the same fault could be ported to the new code: please say so.

## What the engine relies on

- The engine holds no key of a model provider. It passes on an opaque job handle; the last hop of the model path has
  the key.
- It runs no shell and parses no file of a job. That happens in a sandbox.
- Content that comes from outside is labelled, and the label stays with it.
- A configuration names environment variables that hold secrets, never the secrets themselves.
