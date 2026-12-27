---
name: add-targeting-operator
description: Every place a new targeting operator must be added in realm (a clause `op` beside in, notIn, startsWith, semverGte, semverLte) - Go, the TypeScript SDK, the conformance cases, the wire schema, and the UI. Use when adding or changing an operator.
---

# Add a targeting operator

An operator is part of the contract, so the change follows "How a change is
made" in `CLAUDE.md`: its conformance cases come first, red in both SDKs.

1. `sdk/conformance/evaluation.json`: add cases.
2. `pkg/targeting.go`: add an `Operator` constant, list it in `operators`,
   validate its values in `Clause.validate`, and match it in
   `Clause.Matches`.
3. `pkg/targeting_test.go`: add table cases.
4. `sdk/typescript/src/evaluate.ts`: port the matching.
5. `sdk/typescript/src/validate.ts`: port the check of its values, as
   `Clause.validate` checks them on reads.
6. `sdk/schema/realm.schema.json`: list it in `Operator`, with a condition
   on `Clause`'s values, as the semver operators have, when it takes values
   of a form.
7. `http/realm-ui/src/utils/describe.ts`: add a label.

No server change is needed: the server parses a chamber write with
`realm.ParseChamber` (`http/handler.go`) and stores what it re-marshals
(`http/write.go`), so tagged fields round-trip.
