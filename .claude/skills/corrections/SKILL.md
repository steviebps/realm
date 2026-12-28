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

Take the first that fits:

1. **A check.** A tool could have refused the mistake: a linter rule, a
   test, a script that `make lint` or CI runs. Name the check, and the
   mistake it would fail on.
2. **A rule.** Only a reader could have caught it, and it will come up
   again. Name the file it belongs in (the `CLAUDE.md` of the directory it
   is about, a skill, or the PR template) and write the sentence.
3. **Nothing.** It was about this task alone, or an existing rule already
   says it. Name that rule: breaking a rule that exists calls for a check,
   not for a second sentence.

"What holds each rule" in the root `CLAUDE.md` lists the checks there are,
and says a correction made twice gets one.

## 3. Propose, then stop

Show a table: the correction, its sort, and the change. The user picks.
Make only what they pick, as its own change under "How a change is made",
and show each new check fail on the mistake it is for.
