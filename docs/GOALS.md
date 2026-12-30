# Goals

What realm is for, and what comes first. [Principles](design/principles.md)
say how realm decides within a feature; this says which features to spend
time on. The owner sets the goals, and only the owner changes them.

## Who realm is for

Any team that wants an open-source LaunchDarkly and runs it itself. Reaching
more teams (languages, easy adoption) comes before going deeper for installs
with [many tenants](https://github.com/steviebps/realm/issues/136) when the
two pull apart. The work for those installs goes on beside it.

## Where it is going

Several outside teams run realm in production. This is a direction and has no
date. realm collects no usage data, so a team counts once it says so.

## What realm promises

**A change is served within 5 seconds of being saved, by 99% of connected
SDKs.** An SDK whose connection died without its knowing counts against the
99%.

This is a target, not yet proven:

- [Capacity](capacity.md#fan-out-of-one-write) measured one server on one
  laptop, and one write there took 5.2 seconds. It takes a repeatable test,
  with several replicas on shared storage, to show that realm keeps the
  promise.
- An SDK can take 75 seconds to notice a dead connection.

**When an SDK cannot reach realm, the application keeps serving the values it
has, and can find out how old they are.** Keeping them is [a
principle](design/principles.md#an-old-value-beats-no-value), and built.
Telling their age is not: neither the Go `Realm` nor the TypeScript
`ServerClient` does. The age is the time since the SDK last knew it was up to
date. Counting from a value's last change would make a flag nobody edits look
old.

## What comes first

1. **Get realm in front of people:** a website, a five-minute start, honest
   comparisons, and a launch post. This is the work of the first three months
   of 2027.
2. **One native SDK at a time.** Java and Kotlin are next. An SDK evaluates
   locally and passes the cases in `sdk/conformance/` before another starts.

**The checkpoint.** This order rests on a guess: that too few people know
realm. Three months after the launch, talk to the people who tried realm and
did not stay, and decide again what comes first.

## What realm will not do

Store secrets, or records that belong in a database. [Write
flags](guide/flags.md#what-does-not-belong-in-realm) says which those are, and
where to keep them.

## Wanted, with no date

Statistics for experiments, so that a team learns from realm whether a change
helped. This is decided; only the date is open, and what comes first does not
wait for it.

## Undecided

A hosted service. It is neither planned nor ruled out, so work toward it needs
the owner's decision first.
