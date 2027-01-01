# Proposal FX-178-1: the host sets how long a model step may say nothing

**Status: applied in the pull request of FX-178**, because the job asks for a setting of the host. Contract file
touched: `engine/api.go`.

## What changed

`engine.Config` has one more field, `ModelIdle`: how long a model step may say nothing before it counts as broken.
Zero takes 120 s, an estimate.

## Why

A provider, or something between, can hold a connection open and send nothing. Without a limit of its own the engine
waits until the other side closes the connection, and how long that takes is not in the host's hands. A number of the
engine stands in `Config`, as the other waits of a run do.

## Who is affected

Every host gets the limit without doing anything. A host that builds `engine.Deps` with its own `Config` can set
another time. Nothing stored or sent changes.
