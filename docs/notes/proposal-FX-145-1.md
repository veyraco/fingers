# Proposal FX-145-1: the three switches in a manifest's model record

**Change.** `port/pool.go`: the names of the switches of a model record gain `no_max_output`, `no_cache_retention` and
`tools_as_namespaces`, as the wire of a step (`dialect/stepwire/pool.go`) has them.

**Why.** `port` converts `dialect.Switches` as a whole, so the root module does not compile with `dialect/v0.9.0`
without them. It is the same change, line for line, as the one of FX-164, which needs it for the same reason.

**Effect.** A record with the three off is written as before, byte for byte: an off switch is left out.
