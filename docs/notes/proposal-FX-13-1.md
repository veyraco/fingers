# Proposal FX-13-1: a switch for the session headers

**Status: proposed.** Contract file touched: `dialect/api.go`. Nothing in this pull request changes it.

## What is missing

Some providers of the family `openai_chat` keep the requests of one run on one machine when a header names the session.
Three forms are in use, and the corpus records them (`sessionAffinityFormat` in `conformance/dialect/connections.json`):

| Form | Headers |
| --- | --- |
| `openai` | `session_id`, `x-client-request-id`, `x-session-affinity` |
| `openai-nosession` | `x-client-request-id`, `x-session-affinity` |
| `openrouter` | `x-session-id` |

The form is a fact of the connection, so it belongs into the catalogue record (GR606). `Switches` has no field for it.
`openaichat.AffinityHeaders` takes the form as an argument until then.

## The change

```go
	// SessionHeaders names the form in which the provider takes the session of a request as headers: "openai",
	// "openai-nosession" or "openrouter". Empty means that it takes none.
	SessionHeaders string
```

`EncodePrefix` then refuses a value it does not know, as for the other switches.

## Who is affected

The hop that sends the request to the provider, and the catalogue that fills the record. No body changes.

## If it is refused

The sending hop keeps the form in its own record of the connection and calls `AffinityHeaders` with it.
