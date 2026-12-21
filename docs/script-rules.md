# Script rules

Every protocol declares how its traffic pairs and compares with the same rules,
so a script reads the same whatever the protocol. This document describes the
shared model and where protocols differ.

## Rules

A script starts a rule with `<direction>.<protocol>(selector)`. The selector
names the traffic: an HTTP method, host and path, a SQL statement, a Redis
command and key, a metric name, or an event type. Some protocols narrow it
further, such as `status` and `requestHeader` for HTTP ingress, `tag` for
StatsD, and `pairs` for events.

A rule ends with one action:

| Action | Meaning |
|---|---|
| `map(mapping)` | Maps each side's payload, then applies the later rules to the result. |
| `match(normalise?)` | Pairs and compares by the payload, or by what `normalise` returns for it. |
| `compare(check)` | Pairs by the selector alone, then checks the paired payloads with a function, or with a protocol's tolerance. A failed check is a difference. |
| `ignore()` | Never pairs or compares the traffic. |
| `replaces(...sources).using(combine)` | Answers the candidate's traffic from the reference's traffic of the sources, which it claims. |
| `replacedBy(...targets).using(split)` | Splits the reference's reply into replies to the candidate's traffic of the targets, which it offers. MySQL and Redis only. |

`optional()` comes before a deciding action, never `map`. It lets the candidate
leave out the reference's traffic: an unclaimed reference request expires, and a metric
series the candidate never sends passes, without quarantine.

A rule declares nothing until its action ends it, so scripts fail to load if
a rule, such as `egress.mysql(pattern).optional()`, or a replacement has no
action.

Rules apply in declaration order. A `map` rule passes what it returns on to the
later rules, and the first other rule that selects the traffic decides. Traffic
that no rule decides behaves as `match()`.

`map` receives the payload and its side, so one function can map either side.
When the reference's type `R` differs from the candidate's `C`, its parameters
are a tuple union, so TypeScript narrows the payload by the side:

```ts
type Mapping<R, C> = [R, C] extends [C, R]
  ? (payload: C, side: Side) => C
  : (...args: [payload: R, side: "reference"] | [payload: C, side: "candidate"]) => C;
```

Protocols whose payloads have one type use `Mapping<P, P>`.

## Ignoring

An ignored reference request is forwarded and never paired, whether or not it
names a mirrored request. An ignored candidate request that needs a reply
quarantines the candidate as `unmatched`, because no reference reply answers
it. Ignored ingress responses and run results are not compared, and ignored
metrics are dropped from both sides.

## Comparing

A compare rule pairs traffic by its route and request, and by a coarse key
where the protocol has one, such as a Redis command's first key. The protocol
then checks the paired payloads. A check that fails quarantines the candidate
as `divergent`.

## Replacements

`replaces` and `replacedBy` hand a script function claims or offers, one per
source or target pattern. HTTP egress has `replaces` only:

- A claim takes what identifies a reference request of its source, waits for
  it, and returns its reply. A claimed reply answers nothing else.
- An offer takes what identifies a candidate request of its target and the
  reply to give it.

The sources and targets pair as `match()` unless a rule of their own decides
otherwise.

## Protocols

| | Selector | Payload | `compare` checks | Replacements |
|---|---|---|---|---|
| HTTP egress | `METHOD host/path` | the request, decoded as `T` | function | claims of requests and responses |
| HTTP ingress | `[METHOD ]/path` | `{ status, body }` | function | – |
| MySQL | one statement, with `?` | `{ database, statement, values }` | function | claims and offers of rows |
| Redis | `COMMAND [key]` | the command | function, or `{ expireMs }` | claims and offers of replies |
| StatsD | metric name | `{ name, type, tags }` | function of window statistics, or tolerances | – |
| Events | event type | the payload, decoded as `T` | function | – |

Ingress has no pairing, so ingress rules have no `optional`, `replaces` or
`replacedBy`. Ingress events say what the candidate receives with
`payload<From, To>(translate)`, which delivers work rather than comparing it,
and their actions compare run results.
