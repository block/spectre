# SPECTRE: events for background work

## Problem

SPECTRE shadows background work, such as queued jobs and scheduled tasks, through a Connect service. Services must generate and depend on a protobuf client for what is a handful of calls, and payloads travel as base64 bytes.

The model behind the service is also awkward:

- A job is declared twice in scripts: once as an event that starts work, and once as an event that work produces. Each declaration repeats the payload mapping.
- Which of the two a report is was encoded in the event type, such as `sidekiq/perform/VerifySiretWorker` and `sidekiq/push/VerifySiretWorker`.
- The candidate receives the reference's send result, such as a Sidekiq job ID, in place of its own. The candidate has no use for it.
- The outcome of a job, whether it succeeded or failed, is never compared.

## Constraints

- SPECTRE is open source, so the design must not depend on Sidekiq, JSC or any other job system. It must cover any background work, including cron jobs, timers, queued jobs and consumed messages.
- The API is plain HTTP with JSON bodies, plus Server-Sent Events (SSE) for the one stream.
- Scripts declare events by direction, as for the other protocols: running a job is ingress, and enqueuing one is egress.
- SPECTRE compares what both sides enqueue, and the outcome of each job they run.
- The candidate's enqueued jobs never reach its real queue.

Out of scope:

- Proxying queue protocols such as Redis or SQS. Services report their jobs themselves.
- Resuming runs after the candidate's stream closes. Queued runs are dropped, as today.
- Comparing a job system's internal storage, such as the rows a queue library writes.

## Design

### Triggering and handling

An event is one job, or one scheduled tick. Each side reports it in one of two ways:

- **Triggering** is egress. Code enqueues a job, as it would call a dependency. A web request or another job can trigger. SPECTRE pairs the two sides' triggers by request ID, like any other dependency call. The reference's real enqueue still happens. The candidate's enqueue is reported but never sent.
- **Handling** is ingress. The reference takes a job from its real queue and starts to run it. SPECTRE starts a run, sends the same job to the candidate in the candidate's terms, and compares the two results.

The candidate only handles jobs that the reference triggered or scheduled. The jobs it triggers itself are compared and then dropped.

```mermaid
sequenceDiagram
    participant RW as Reference web request
    participant RQ as Reference job (Sidekiq)
    participant S as SPECTRE
    participant C as Candidate (JSC)

    Note over RW,C: Triggering, paired by the request's ID
    RW->>S: POST /events (kind trigger, VerifySiretWorker)
    RW->>RQ: real enqueue
    C->>S: POST /events (kind trigger, VerifySiretJob)
    Note over C: the real enqueue is skipped
    Note over S: scripts map and compare the payloads

    Note over RW,C: Handling, later and independent of the trigger
    C->>S: GET /events (SSE, held open)
    RQ->>S: POST /events (kind handle, VerifySiretWorker)
    S-->>RQ: run_id
    S-->>C: run (VerifySiretJob, mapped payload)
    Note over RQ,C: dependency calls carry run_id, and egress pairs them
    RQ->>S: POST /events/{run_id}/result
    C->>S: POST /events/{run_id}/result
    Note over S: scripts map and compare the results
```

A run ID is a request ID. Both sides pass it on to every dependency call they make for the run, in the `baggage` header and in MySQL comments, as they do for a mirrored request. Triggers made during a run therefore pair within the run.

### HTTP API

SPECTRE serves the API on two listeners, as today: one for the reference and one for the candidate. Both must be on a loopback address or a unix socket. SPECTRE tells the sides apart by the listener a call arrives on.

| Endpoint | Reference | Candidate |
| --- | --- | --- |
| `POST /events` with `kind: trigger` | Reports a job it enqueued | Reports a job it would have enqueued |
| `POST /events` with `kind: handle` | Reports a job it is starting to run | Refused, because only the reference starts work |
| `GET /events` | Not served | SSE stream of runs to handle |
| `POST /events/{run_id}/result` | Reports the run's result | Reports the run's result |

#### Reporting an event

```http
POST /events
Content-Type: application/json
baggage: spectre_request_id=srid_01j...

{
  "kind": "trigger",
  "type": "sidekiq/VerifySiretWorker",
  "payload": {"merchant_token": "MT1", "legal_entity_token": "LE1", "merchant_exists": true},
  "attributes": {"jid": "4f0c2a9e1b7d3c5a8e6f0b2d"}
}
```

| Field | Meaning |
| --- | --- |
| `kind` | `trigger` or `handle`. |
| `type` | The side's own name for the job, such as its worker class. |
| `payload` | The job's arguments, as a JSON object. |
| `attributes` | Optional string values that are logged but never compared, such as a job ID or a retry count. |

A **trigger** returns `204` without waiting for the other side:

- It pairs by the `spectre_request_id` in `baggage`, as other egress traffic does.
- A reference trigger without an ID belongs to no mirrored request or run, so it is never compared.
- A candidate trigger without an ID quarantines the candidate as `pairing`.
- Within `--match-window`, a payload that differs quarantines the candidate as `divergent`, and a missing trigger as `unmatched`, as for other egress traffic.

A **handle** from the reference returns `200` with `{"run_id": "srid_01j..."}` when the run is shadowed, and `204` when it is not. A run is shadowed when all of these hold:

- A script declares the type.
- The migration state lists the type in a migrated node.
- The candidate is not quarantined.
- A candidate stream is open and has room for another run.

Without a run ID, the reference runs the job as usual and nothing is compared.

#### Receiving runs

The candidate holds `GET /events` open with `Accept: text/event-stream`. SPECTRE sends the response headers at once, which tells the candidate that runs can now reach it. Each run is one SSE event, in the candidate's terms:

```
event: run
data: {"run_id":"srid_01j...","type":"jsc/VerifySiretJob","payload":{"merchantToken":"MT1","legalEntityToken":"LE1","merchantExists":true},"attributes":{"jid":"4f0c2a9e1b7d3c5a8e6f0b2d"}}

: keepalive
```

- Attributes pass through unchanged.
- Events carry no SSE `id`, and SPECTRE ignores `Last-Event-ID`. Runs queued when the last stream closes are dropped, so there is nothing to resume.
- A comment line every 15 seconds keeps idle connections open and lets SPECTRE notice clients that have gone away.

#### Reporting a result

```http
POST /events/srid_01j.../result
Content-Type: application/json

{"failure": {"retryable": true}}
```

The body is the side's own description of how the run ended, as a JSON object of the type its schema declares. SPECTRE does not interpret it. Scripts map the reference's result into the candidate's terms and compare the two. Both result posts return `204`.

#### Errors

Errors return a JSON body of the form `{"error": "message"}`.

| Status | When |
| --- | --- |
| `400` | The body is malformed, or `type` or `kind` is missing or unknown. |
| `404` | `GET /events` on the reference listener, or a result for an unknown or expired run. |
| `409` | The candidate posts a `handle`, which also quarantines it as `unmatched`. A second result for the same run. A candidate trigger without a request ID, which also quarantines it as `pairing`. A candidate result for a run it was never sent, which also quarantines it as `pairing`. |
| `503` | Candidate work is refused, because the candidate is quarantined or the mirror is stopping. |

### Script API

Each direction declares event types with the shared script rules (`docs/script-rules.md`). `ingress.event` starts a rule for a job type that the reference handles, and so how its runs reach the candidate and how their results compare. `egress.event` starts a rule for a job type that a service triggers, and so how its triggers pair.

```ts
declare module "spectre" {
  export interface Ingress {
    /** Starts a rule for a reference event type whose runs are shadowed. */
    event(type: string): IngressEventRule;
  }

  export interface IngressEventRule {
    /** Names the candidate's type. Without it, the candidate uses the reference's type. */
    pairs(type: string): IngressEventRule;
    /** Maps the reference's payload, of type From, to what the candidate receives, of type To. */
    payload<From extends object, To extends object>(translate: (payload: From) => To): IngressEventRule;
    /** Actions apply to run results. */
    map<R extends object, C extends object>(mapping: Mapping<R, C>): void;
    match<T extends object>(normalise?: (result: T) => T): void;
    compare<T extends object>(check: (reference: T, candidate: T) => boolean): void;
    ignore(): void;
  }

  export interface Egress {
    /** Starts a rule for a reference event type whose triggers pair. */
    event(type: string): EgressEventRule;
  }

  export interface EgressEventRule {
    /** Names the candidate's type. Without it, the candidate uses the reference's type. */
    pairs(type: string): EgressEventRule;
    /** Lets the candidate leave out a reference trigger of this type without quarantine. */
    optional(): EgressEventRule;
    /** Actions apply to trigger payloads. */
    map<R extends object, C extends object>(mapping: Mapping<R, C>): void;
    match<T extends object>(normalise?: (payload: T) => T): void;
    compare<T extends object>(check: (reference: T, candidate: T) => boolean): void;
    ignore(): void;
  }
}
```

- **Each rule has only the methods that apply to its direction.** Only triggers can be optional, and only runs deliver a translated payload.
- **A service that both triggers and handles a job declares it twice.** The script shares the translation function between the two declarations.
- **Only types with an `ingress.event` rule are shadowed.** A handle of any other type answers `204`.
- **Traffic that no rule decides** is delivered unchanged and compares unchanged as JSON of any shape.
- **Normalisers apply as usual.** `field` and `message` normalisers on the compared types apply to payloads and results.

These are the proact jobs written in the new API:

```ts
import { egress, ingress } from "spectre";
import type { SidekiqResult, VerifySiretWorker } from "proact.reference";
import type { JscResult, Tick, VerifySiretJob } from "proact.candidate";

const toJob = (args: VerifySiretWorker): VerifySiretJob => ({
  merchantToken: args.merchant_token,
  legalEntityToken: args.legal_entity_token,
  merchantExists: args.merchant_exists,
});

// The reference's Sidekiq worker becomes the candidate's JSC job.
ingress
  .event("sidekiq/VerifySiretWorker")
  .pairs("jsc/VerifySiretJob")
  .payload<VerifySiretWorker, VerifySiretJob>(toJob)
  // Ruby and Kotlin errors differ, so compare only whether the run failed and would retry.
  .map<SidekiqResult, JscResult>((result, side) =>
    side === "reference" ? { failure: result.error && { retryable: result.error.retry } } : result);
ingress.event("sidekiq/VerifySiretWorker").match<JscResult>();
// Enqueuing the same job pairs under the candidate's type.
egress
  .event("sidekiq/VerifySiretWorker")
  .pairs("jsc/VerifySiretJob")
  .map<VerifySiretWorker, VerifySiretJob>((args, side) => (side === "reference" ? toJob(args) : args));
egress.event("sidekiq/VerifySiretWorker").match<VerifySiretJob>();

// A scheduled task that both sides name alike.
ingress.event("cron/refresh-rates").match<Tick>();
```

Compared with the previous API, `payload` on both directions and `result` on ingress are replaced by the shared actions: an egress `payload<From, To>(map)` is `map<From, To>`, and `ingress.event`'s `payload` only says what the candidate receives. The migration state keeps its kinds. `ingress[event]` lists the reference types a node handles, and `egress[event]` marks a node that triggers events.

### Integrating services

The reference here is a Ruby service on Sidekiq, and the candidate is a Kotlin service on JSC. The same pattern fits other job systems.

**Reference (Sidekiq)**

- A server middleware wraps `perform`:
  1. It posts a `handle` with the worker class and arguments.
  2. If it gets a run ID back, it sets the ID in the thread's baggage and MySQL comments.
  3. When `perform` returns or raises, it posts the result.
- Each Sidekiq attempt is its own run, so a retry is a new run.
- A client middleware wraps every enqueue. It posts a `trigger` under the current request ID, then lets the real enqueue proceed.
- Scheduled jobs reach Sidekiq as ordinary jobs, so cron needs nothing more.

**Candidate (JSC)**

- A listener holds `GET /events` open. It calls the JSC handler in-process for each run, under the run's baggage, and then posts the result.
- The listener never retries a run. The reference's retries drive the candidate's.
- An enqueue hook posts a `trigger` and skips the real enqueue. It returns what JSC's callers expect, such as an already-completed pending job.
- One setting turns shadowing on. It enables the hook's skip and turns off the candidate's own consumers and schedules for migrated jobs. Cutover flips them together.

The candidate's dependency calls are answered from the reference's replies, so a dependency failure that fails the reference's attempt fails the candidate's in the same way.

### Timeouts and quarantine

- A run must finish within `--event-run-timeout` of the reference's `handle`, which defaults to 5 minutes. Jobs can run for longer than a request should, so runs do not share `--candidate-timeout`.
  - A candidate result that does not arrive in time quarantines the candidate as `unable`.
  - A run whose reference result never arrives expires without quarantine, as a cancelled reference request does.
  - A queued run that is dropped because the last candidate stream closed expires without quarantine. The candidate never received it.
- Results that differ after mapping and normalising quarantine the candidate as `divergent`, with the protocol `event` and the event type as the route.
- Dependency calls and triggers in a run pair as other egress traffic does.

## Alternatives considered

| Option | Why not |
| --- | --- |
| Keep the Connect service | Clients need generated protobuf code for a handful of calls, and payloads travel as base64. |
| A separate endpoint for triggers | Triggering and handling report the same job. One endpoint with a `kind` field keeps them one concept. |
| Encode the kind in the event type | Services must invent a type name per kind, such as `sidekiq/push/...` and `sidekiq/perform/...`, for what is one job. |
| One top-level `event` declaration for both kinds | Breaks the direction-first shape of the other protocols, needs a protocol-specific module export, and mixes trigger-only and run-only methods on one rule. |
| Long polling instead of SSE | Between polls no candidate is connected, so SPECTRE cannot tell whether anyone would pick up a run. |
| Replay the reference's send result to the candidate | The candidate has no use for a value such as a Sidekiq job ID. Comparing outcomes in scripts is what matters. |
| Let the candidate's enqueue reach the database and have SPECTRE ignore it | Needs a new MySQL rule and invented insert IDs. The candidate already runs with a shadowing setting that can skip the enqueue. |
| Proxy Redis or another queue protocol | Helps only when both sides use the same queue. It does not cover jobs that move between transports, such as Sidekiq to JSC, or timers that use none. |

## Risks

- **Code that production never runs.** The candidate's listener and the skip in its enqueue hook run only while shadowing. Keep them small, put them in the shared job framework, and test them there.
- **Long jobs.** A run that takes longer than `--event-run-timeout` quarantines the candidate as `unable`. A long job whose sides drift further apart than `--match-window` quarantines it as `unmatched`. Both show up as quarantines on long-running job types.
- **Rare jobs.** SPECTRE only shadows runs that the mirror's reference picks up. A job that runs once a day, or takes a cluster-wide lock, may seldom run there. It shows up as a migrated job type with few or no shadowed runs.
- **Middleware order.** The reference's handle middleware must run after any middleware that can skip a job, such as a lock. Otherwise the candidate runs jobs that the reference skipped, and its dependency calls and triggers in those runs quarantine it as `unmatched`.

## Rollout

1. Replace the Connect service with the HTTP API, the SSE stream and the reworked `ingress.event` and `egress.event` declarations in one release. This breaks the public protocol and the script API, which is acceptable while the version is 0.x.
2. Rename `--event-trigger-queue` to `--event-run-queue`, because "trigger" now means enqueuing, and add `--event-run-timeout`.
3. Remove the event protobuf package, its generated Go packages, and replaying the reference's send results.
4. Rewrite the Events section of `USAGE.md` for the HTTP API and the reworked declarations.
5. Build the reference's Sidekiq server and client middleware, and the candidate's listener, enqueue hook and shadowing setting.
6. Shadow one job type at a time by listing it in a migrated node under `ingress[event]`.

To back out a job type, move it to a pending node. SPECTRE then returns no run ID for it, and the reference runs the job as usual.

## Open questions

- Results are mapped one way, from the reference's terms into the candidate's. Would mapping both sides into a shared type make cross-language outcomes easier to compare?
- Should the keepalive interval be a flag, or stay fixed at 15 seconds?

## References

- [Context propagation](https://github.com/block/spectre/blob/main/docs/002-context-propagation.md)
- [Migration plan](https://github.com/block/spectre/blob/main/docs/006-migration-plan.md)
- [Protocol providers](https://github.com/block/spectre/blob/main/docs/009-protocol-providers.md)
