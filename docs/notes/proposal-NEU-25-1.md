# proposal-NEU-25-1: what the family `openai_responses` needs outside its package

NEU-25 wrote the family in `dialect/openairesponses` and changed no contract.

1. **A constant `dialect.OpenAIResponses = "openai_responses"`** in `dialect/api.go`, beside `OpenAIChat` and
   `AnthropicMessages`. The package has its own `Name` until then. Recommended: add it.
2. **Registration** of the family in the programs, `local/` and wherever a family is chosen by its name, after
   `dialect/v0.6.0` is tagged and `go.mod` requires it. A job of its own.
3. **Summaries of the reasoning.** A switch that asks for them (`reasoning.summary`), because a provider may give them
   only to some accounts. Recommended: add it when a person is to see the reasoning.
4. **What a provider puts on a text** (the `phase` of a message): the engine drops the `Opaque` of a text delta.
5. **One home for the JSON helpers** that `openaichat` and `openairesponses` both hold, in `dialect/internal`.
