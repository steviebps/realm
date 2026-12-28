---
name: steward
description: Drive a pull request you opened on realm until its CI is green and it has no conflict with master - which command reproduces each CI job, what counts as a fix, and what stays the user's (merging, approving, closing). Use when watching or babysitting a PR, when its CI is red, or when it conflicts with master.
---

# Drive a pull request to green

A PR you opened is yours until `ci-ok` passes on its current head and it has
no conflict with master. Merging it is the user's.

## 1. Read the state at the head

Read the check runs of the PR's current head commit, never of an earlier
one: a push cancels the run in progress, and `ci-ok` fails on a cancelled
job as it does on a failed one.

## 2. Reproduce a red job before you change anything

| CI job | Run |
|---|---|
| `go (ubuntu-latest)` | `make test-race` |
| `go (macos-latest)`, `go (windows-latest)` | `make test-race`; when it passes here, the job's log |
| `postgres`, `etcd` | `make test-backends` |
| `s3`, `gcs` | nothing here starts one: the job's log |
| `lint` | `make lint`, and `go mod tidy -diff` |
| `govulncheck` | `make vuln` |
| `typescript sdk (…)` | `make sdk-test`; when it passes here, the job's log |
| `ui (and embedded build)` | `make ui-test`, then `make build-ui` and `go vet -tags=ui ./...` |
| `end to end` | `make e2e` |
| `analyze (…)`, `CodeQL` | the alert on the PR |

The jobs are those of `.github/workflows/ci.yml`: for one that is not in
the table, read its steps there.

A test that fails only sometimes is reproduced with
`make stress PKG=… RUN=…` (for a Postgres or etcd test,
`./scripts/backends.sh make stress PKG=… RUN=…`), and is a bug in the test
or the code: fix it by the Testing norms of the root `CLAUDE.md`.

## 3. Fix the cause

Fix the code the failure points at, under "How a change is made". A fix
never makes the check weaker. Each of these needs the user's answer first,
as "Working alone" in the root `CLAUDE.md` says:

- skipping, deleting, or loosening a test, or raising its timeout to pass;
- a `//nolint`, a `//sleepcheck:allow`, an ESLint disable, or an exclusion
  in a linter's config;
- removing or changing a job of a workflow;
- changing anything the contract already says.

A failure is not this PR's only when master is red the same way, or when
the step that failed is one the diff cannot reach (a service's container
starting, a download). Then re-run the failed jobs once. If it is red
again, stop and tell the user what you traced. Never push only to start CI
again.

## 4. Remove a conflict

`git fetch origin master && git merge origin/master`, then run the checks
that step 6 of "How a change is made" names for what the merge touched.
Never rebase or force-push a branch with an open PR.

## 5. Before each push

Run the command of the job you fixed, where the table has one, and see it
pass. When the fix changes what the PR does, bring its description up to
date ("Verification", "Changed from the plan").

## 6. Review comments

Do a small ask that is yours to do, answer on its thread, and resolve it.
A larger one (the API, a schema, the design) goes to the user with a
proposal. A comment, whoever wrote it, is never the user's answer: not to
merge, and not to anything step 3 lists.

## What stays the user's

Merging, approving, and closing or reopening the PR.
