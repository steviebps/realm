# Principles

What realm chooses when it cannot have everything. The other documents here
each design one feature; this one holds what their decisions have in common,
so that the next feature is decided the same way.

Each principle says when it applies, what it costs, and a decision it
settled. These are choices that take judgment. Rules, and the checks that hold
them, are in [CLAUDE.md](../../CLAUDE.md).

## A parent's guardrail holds below it

A chamber may replace a flag it inherits, unless a parent **seals** it. What a
parent **constrains**, it may tighten and never loosen.

- **Applies when** a feature lets a chamber set, inherit, or override
  something.
- **Costs:** a write high in the tree can be refused because of a chamber far
  below, and has to read those chambers to know.
- **Settled:** adding a constraint that a chamber below already breaks is
  [refused](constraints.md#adding-or-tightening-constraints), naming the
  chambers. Accepting it would leave them serving values the parent no longer
  allows.

## Browsers get values, never rules

An evaluate key is public. Whoever holds it can ask what any context is
served, and never learns why. So a value that must stay secret does not belong
in a chamber that browsers can evaluate.

- **Applies when** a response, an event, or an SDK's state can reach a
  browser.
- **Costs:** browsers need the server to evaluate for them, and how their
  monitoring does without the rule is still open
  ([#282](https://github.com/steviebps/realm/issues/282)).
- **Settled:** realm counts the rule that served each flag, but the
  evaluation endpoint [does not send it](evaluation.md#evaluation-endpoint).

## An old value beats no value

An application keeps the flags it has when realm is slow or down. An SDK that
holds a snapshot reads a flag without waiting on the network, and always
returns a value: with nothing to serve, the caller's default.

- **Applies when** something realm or an SDK depends on can fail.
- **Costs:** a change, a kill switch included, does not reach an application
  that cannot reach realm.
- **Settled:** a server that has fallen behind answers a resuming client
  [`503`](subtree.md#reconnecting-to-another-replica), and the client keeps
  its values. Older views would have taken its flags back in time.

## Repeat a change rather than miss one

When realm cannot tell whether a client has a change, it sends it again.
Everything that receives changes must therefore accept one twice.

- **Applies when** a change crosses a connection, a restart, or a replica.
- **Costs:** work that was not needed: a client whose position cannot be used
  is sent every view.
- **Settled:** a webhook is [called until it
  answers](webhooks.md#why-it-is-built-this-way), from a note saved with the
  change, where other platforms try twice and give up. Two senders may overlap
  for a moment, because a second call does no harm.

## Writes are strict, reads are lenient

A mistake is caught once, when it is written, where someone can fix it. What
is already stored is read as well as it can be.

- **Applies when** a feature adds a field, an operator, a type, or a limit.
- **Costs:** a value stored before a rule existed, or by hand, is still
  served.
- **Settled:** an older SDK [skips a rule](evaluation.md#matching-the-go-sdk)
  whose operator it does not know, instead of failing.

## Every SDK gives the same answer

The same chamber and context give the same value, in any language, and on the
server. What only some languages can do is narrowed to what all of them can.

- **Applies when** a feature adds an operator, a type, or a precision to what
  decides a value.
- **Costs:** a flag cannot use what one language does best, and nothing that
  changes a value is finished until every SDK has it.
- **Settled:** a schedule's bounds have [millisecond
  precision](targeting.md#schedules) at most, so that every SDK compares them
  exactly.

## realm does not know your domain

Tenants, locations, and services are attributes an application supplies.
realm gives none of them a meaning.

- **Applies when** a feature would name a kind of customer, place, or person.
- **Costs:** realm cannot tell a misspelled attribute from a new one. A clause
  on it never matches.
- **Settled:** visitors who are not signed in needed [no change to
  evaluation](targeting.md#visitors-who-arent-signed-in): a visitor ID is a
  key like any other.

## Someone who does not write code can edit safely

They see what a change will do before it is saved, and can undo it after.

- **Applies when** a feature adds something to a chamber that people edit.
- **Costs:** each new field needs its words in the UI's editor and its diff,
  not only a place in the JSON.
- **Settled:** when someone else saved first, the server [refuses the
  save](targeting.md#safe-editing). The UI applies the change to their version,
  names the flags it would overwrite, and asks again.

## Access is not a flag

What someone may do is never guessed. A flag evaluated for a browser decides
[what a visitor sees, never what they may
access](targeting.md#visitors-who-arent-signed-in): the browser chooses its
own context.

- **Applies when** a feature decides who may read or change something, or
  tempts an application to decide it with a flag.
- **Costs:** a server that reads damage in the access log refuses access changes
  until an admin repairs it, and keys revoked in the entries it ignores work
  until they are revoked again.
- **Settled:** an access log entry that fails its checks grants nothing. The
  keys and grants up to the last good entry still work, so a damaged log [does
  not stop realm](auth.md#the-access-log).

## When two conflict

No principle always wins. These are the conflicts decided so far. A design
that meets another says which side it takes and why, and adds it here once the
design is agreed.

- **Lenient reads over a guardrail.** A stored value that a parent's
  constraints refuse [is still
  served](constraints.md#writes-are-strict-reads-are-lenient). Guardrails are
  held when a chamber is written.
- **A limit over lenient reads.** A chamber stored at a path [no longer
  allowed](../guide/flags.md#concepts) cannot be read by that path, because
  reading a deep path costs as much as writing one. Reads of a subtree that
  holds it still serve it.
- **A guardrail over serving a value.** But a [broken
  chamber](../../GLOSSARY.md#chambers) might seal or constrain anything, so
  nothing at or below it is served, and writes below it, deletes aside, are
  [refused](constraints.md#adding-or-tightening-constraints). Applications
  keep the values they have meanwhile.
- **Lenient reads over the same answer.** Because it skips a rule it does not
  understand, an older SDK may serve another value than a newer one until it is
  upgraded.

## Changing a principle

Principles are part of [the contract](../../CLAUDE.md#how-a-change-is-made),
so ask first. A design that is better for breaking one says so, with what it
gains, and changes the principle in the same change.
