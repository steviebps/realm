---
name: test-an-idea
description: Test a new idea for realm before it is planned - hold it against the goals, the design principles, and what was already decided, then run the cheapest experiment that could prove it wrong, and give a verdict. Use when "How a change is made" asks for it before a plan or design doc, and when asked whether realm should do something, or which of several ways is best.
---

# Test an idea before planning it

The result is a verdict with its evidence. It changes nothing in the
repository, and it is not the user's approval: "How a change is made" in
`CLAUDE.md` still asks for that.

## 1. Say what it is for

In two sentences: who has which problem today, and what they could do after.
Name the evidence that they have it (an issue, the user's words, a
measurement), or say that there is none: that weighs against anything realm
would have to keep forever, such as an operator, a field, or a route.

## 2. Hold it against what is decided

1. Read `docs/GOALS.md`, and write which goal the idea serves, or that it
   serves none. If it needs something under "What realm will not do", look for
   a form that does not. If there is none, go straight to "Give the verdict":
   drop it. If it needs something under "Undecided", finish this list, then
   give the verdict without an experiment: the choice is the user's.
2. Grep `docs/design/`, `docs/ARCHITECTURE.md`, and the titles of the issues
   (closed ones too) for the idea's own words and their synonyms, and read
   only what matches: the files are long. A refusal is as often one sentence in
   a design as an entry under "Non-goals" or "Alternatives considered".
3. Read `docs/design/principles.md`. For each principle whose "Applies when"
   covers the idea, write whether it speaks for the idea or against it, and
   how. Leave out the ones that do not apply.

If the idea was already refused, or breaks a principle:

- Look for a form of it that avoids that, and go on with that form.
- If there is none, go on only when you can say what has changed since it was
  refused, or what breaking the principle gains ("Changing a principle" in
  `principles.md`). The verdict says so, and the choice is the user's.
- Otherwise skip step 3. The verdict is to drop it, citing what stands in the
  way.

## 3. Try to prove it wrong

List what must be true for the idea to work, and be worth it, and keep what
would sink it if it were false. First answer what the code or a document can:
the citation is the evidence. When the idea relies on a dependency's feature or
on other software (a proxy, a browser, a cloud service), read that feature's
security advisories and that software's own documentation. Then test the rest,
the least certain first, and stop at the first that sinks the idea. For each:

1. **Write the prediction first:** what you will run, and the result that
   would make you drop or change the idea.
2. **Run the cheapest thing that can give that result.** Usually one of:
   - a throwaway test or benchmark of the one function in question
   - a script against a server: `go build -o <dir>/realm .` and
     `<dir>/realm server --dev` (killing a `go run` leaves its server up), or
     `verify-realm` when the idea needs the UI or credentials
   - the same case in both SDKs, when they could differ
   - two rough versions side by side, when the choice is how it feels to use
3. **Keep the command, its output, and how much a number varies between
   runs.** If the result surprises you, check the experiment before you
   believe it.

Work in a scratch directory. To change realm's code, or build its UI, copy it
there first (`git archive HEAD | tar -x -C <dir>`), and leave the checkout as
it is. The experiment's code is not the start of the change. Send nothing
anywhere but to servers you started.

A question that needs something you do not have (production traffic, a real
user, a paid service) goes under "Still open".

## 4. Give the verdict

- **The idea:** step 1's sentences.
- **Verdict:** go, change it (to what), drop it, or the user's choice (what
  the goals leave undecided). Something else that solves the problem, such as
  a paragraph in a guide, is "change it".
- **Goal:** the one it serves, or none, and anything it needs that the goals
  rule out or leave undecided.
- **Principles:** the ones that apply, and how the idea stands to each.
- **Evidence:** the prediction, what you ran, and what came out.
- **Turned down:** the other forms you considered, each with its reason. In a
  design doc these go under "Alternatives considered".
- **Still open:** what you did not test, and what it would take.

A go, or a change whose new form held up in step 3, goes in the plan or the
design doc, which the user approves. On a drop, on a choice that is the
user's, or when a question that could sink the idea is still open, stop and
give the verdict to the user.
