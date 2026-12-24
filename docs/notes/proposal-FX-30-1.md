# Proposal FX-30-1: OpenTelemetry export, and settings in YAML

**Status: accepted, way A.** This repository gets no requirement for OpenTelemetry or YAML. The program of a platform exports the
numbers of `engine.Stats`, `lifecycle.Stats` and `Describe`, and reads its settings in its own form. A number that it misses becomes
a field of `Stats`. It makes the spans of a finished turn afterwards from `StepRecord` and `TimingRecord` (`port/records.go`),
which carry the times of the parts of a turn. Way B comes only when that does not answer a question about a real run.
`fingers-dev` keeps JSON.

## The question

The server of an engine copy should export traces and numbers with OpenTelemetry, and a program that runs a copy should read
one YAML file. The Go standard library has neither, and this repository adds no requirement without a decision. Which
requirements may come, and into which module?

## What stands today

- `engine.Stats`, `lifecycle.Stats` and `EngineService.Describe` give the numbers of a copy. `server.Deps.Alarm` and
  `server.Deps.Log` give a program what a person has to see. A program can export all of it without a change here.
- `cmd/fingers-dev` reads JSON. Every JSON file is a YAML file too, so its files stay valid whatever is decided.

## The ways

| | What it means |
| --- | --- |
| A. The platform's program exports | The requirements `go.opentelemetry.io/otel` with its SDK and an exporter stand in the module of the program that runs a copy. This repository gets none. The engine opens no spans inside a turn |
| B. The API alone comes here | `go.opentelemetry.io/otel/trace` and `/metric` become requirements of the root module, and `server` and `engine` open spans. The SDK and the exporter stay with the program |
| C. An interface of our own | `server.Deps` gets a small `Trace` interface. No requirement, but one more contract to keep |

## Recommendation

A now, and B when a question about a real run cannot be answered from its journal and the numbers. For the settings: keep JSON
in `fingers-dev`; a platform's program chooses its own form.
