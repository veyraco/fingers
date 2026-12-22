// Package schema reads the arguments of a tool call, brings them to the form the tool's JSON Schema most likely
// meant, and says in short lines why they do not fit (GR615, TS6; docs/port/MAP.md, row toolcall/schema).
//
// A model writes `"42"` for a number, one value for a list, or null for a property it wanted to leave out. Refusing
// those calls costs a turn each, so Schema.Check coerces first and validates the result. What fits is never changed
// further, and what cannot be coerced stays as it is and is reported.
//
// Invariants:
//
//   - A Value is never changed once it exists. Coercion copies the paths it changes and shares the rest, so the
//     arguments in the transcript stay what the model wrote (DV-22).
//   - Work and memory are bounded (budget.go). Neither a schema nor a value can make a check run for ever, use up the
//     stack or fill the memory: nesting ends at 512 levels, a reference that leads back to itself with the same value
//     is cut, and results behind references are remembered within one check. One check has a number of visits, a number
//     of schema nodes that are open inside each other (10,000), and one count of the bytes of everything it keeps;
//     above any of them it gives up with ErrTooMuchWork. Compile limits the text of a schema and counts what it keeps,
//     and gives up with ErrSchemaTooLarge.
//   - Patterns are matched with Go's regexp only, whose time is linear in the text. A pattern it cannot express (look
//     around, back references) or that is very large is not checked here; the tool's owner checks its arguments again.
//
// The three passes of the coercion, the conversion table, the wording of the errors and the format checks are ported
// from the legacy package schema, whose conversion rules and formats come from TypeBox 1.3.27 (MIT; see
// THIRD_PARTY_NOTICES/typebox-LICENSE). The dialect is JSON Schema 2020-12, as in the legacy validation of tool calls,
// with the draft 7 forms that real tools still send: `items` as a list, `additionalItems` and `dependencies`.
package schema
