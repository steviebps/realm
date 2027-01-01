---
name: add-constraint-keyword
description: Every place a new constraint keyword must be added in realm (the JSON Schema subset a flag's constraints accept, such as minimum, enum, or maxLength) - Go, the UI's port, the conformance cases, the wire schema, the TypeScript types, and the design doc. Use when adding or changing a keyword of constraints.
---

# Add a constraint keyword

A keyword is part of the contract, so the change follows "How a change is
made" in `CLAUDE.md`: its conformance cases come first, red in both suites.

1. `sdk/conformance/constraints.json`: add cases.
2. `pkg/schema.go`: parse and cross-check it in `parseSchema`, check it in
   `Schema.validate`, and list it in `schemaKeywords` and `typeKeywords`.
3. `http/realm-ui/src/utils/constraints.ts`: port both the parsing and the
   check.
4. `sdk/schema/realm.schema.json`: add it to `Constraints` (its
   `properties`, and the `…Constraints` entries of the types it is about).
5. `sdk/typescript/src/types.ts`: add it to `Schema`. The UI's
   `http/realm-ui/src/models/response.ts` re-exports the wire types from
   it.
6. `docs/design/constraints.md`: describe it, and add it to the list of
   keywords in `docs/guide/flags.md`.
