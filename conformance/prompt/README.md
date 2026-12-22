# Vectors for the system prompt

What the frozen TypeScript code puts into the system prompt. The written form of texts and the fields `about`,
`expect` and `deviation` are described in [the tool vectors](../tools/README.md).

| File | Holds | Vectors |
| --- | --- | --- |
| `system-prompt.json` | The sections for fixed inputs, in order, and the text a provider gets | 27 |
| `patches.json` | The change between two prompts, and the message that tells the model about it | 10 |
| `tools.json` | Description, parameters, line in the list and rules of each built-in tool | 7 |

- `builtin_tools` in the options stands for the lines and the rules of `tools.json`.
- `/opt/fingers` stands for the folder of the installed program, `/workspace` for the working directory.
- The order of the keys of `sections` is the order in the prompt.
- `update` is the text of a change in the middle of a conversation, `leading` the text of the same message at its start.
