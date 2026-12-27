---
name: add-targeting-operator
description: Every place a new targeting operator must be added in realm (a clause `op` beside in, notIn, startsWith, semverGte, semverLte) - Go, the TypeScript SDK, the conformance cases, the wire schema, the UI, and the docs that list operators. Use when adding or changing an operator.
---

# Add a targeting operator

An operator is part of the contract, so the change follows "How a change is
made" in `CLAUDE.md`: steps 1 and 2 come first, red in every suite that runs
them (`sdk/CLAUDE.md` names the suites).

1. `sdk/conformance/evaluation.json`: add cases.
2. `sdk/schema/realm.schema.json`: list it in `Operator`, with a condition
   on `Clause`'s values, as the semver operators have, when it takes values
   of a form.
3. `pkg/targeting.go`: add an `Operator` constant, list it in `operators`,
   validate its values in `Clause.validate`, and match it in
   `Clause.Matches`.
4. `pkg/targeting_test.go`: add table cases.
5. `sdk/typescript/src/types.ts`: add it to `Operator`.
6. `sdk/typescript/src/evaluate.ts`: port the matching.
7. `sdk/typescript/src/validate.ts`: add it to `operators`, and port the
   check of its values, as `Clause.validate` checks them on reads.
8. `http/realm-ui/src/utils/describe.ts`: add a label, to both
   `OPERATOR_LABELS` and `VERBS`.
9. Search the repository for an existing operator's name, and for the new
   one: the docs and comments that list the operators need the new one, and
   a test that uses the new name as an operator no SDK knows needs another.

No server change is needed: the server parses a chamber write with
`realm.ParseChamber` (`http/handler.go`) and stores what it re-marshals
(`http/write.go`), so tagged fields round-trip.
