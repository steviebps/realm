---
name: corrections
description: At the end of a session, list what the user corrected and propose for each a check, a rule, or nothing, so the same correction is not needed twice. Changes nothing until the user picks.
disable-model-invocation: true
---

# Turn this session's corrections into checks

A correction is a message of the user's that changed what you were doing or
had done: a redirect, a "no", a question that showed a mistake, a preference
stated because you went against it. Praise, new requests, and answers to
your own questions are not corrections.

## 1. List them

Read the session from its start, a summary included. For each correction
give the user's words, what you had done, and what you did instead. Leave
out none because it is small or unflattering.

## 2. Sort each one

First find whether a rule already says it: in the root `CLAUDE.md`, the
`CLAUDE.md` of the directory it is about, or a skill. Then take the first
that fits:

1. **A check.** A tool could have refused the mistake: a linter rule, a
   test, a script that `make lint` or CI runs. Name the check, and the
   mistake it would fail on. "What holds each rule" in the root `CLAUDE.md`
   lists the checks there are.
2. **A rule.** Only a reader could have caught it, it will come up again,
   and no rule says it yet. Name the file it belongs in and write the
   sentence.
3. **Nothing.** It was about this task alone, or a rule already says it and
   no tool could hold it. Name that rule: a second sentence would not have
   stopped the mistake either.

## 3. Propose, then stop

Show a table: the correction, its sort, and the change. The user picks.
Make only what they pick, as its own change under "How a change is made",
and show each new check fail on the mistake it is for.
