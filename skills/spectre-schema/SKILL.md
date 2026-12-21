---
name: spectre-schema
description: Manage the SPECTRE comparison scripts, schema declarations, and descriptors for a service. Use when adding a route or dependency, or when a comparison fails on a difference that does not matter.
---

You need to be in a root directory of the service being migrated, and have `spectre` CLI tool available.

# Write the comparison scripts

Both proxies load every script in `spectre/scripts/`.
A script imports the `spectre` module; run `spectre gen module --output=spectre/spectre.d.ts` to get its declaration for an editor.
Keep it out of `spectre/schema/`, which cannot redeclare the module.

- Type each route's responses with `ingress.http("<METHOD> /<path>").match<Response>()`.
- Skip a route that cannot be compared with `ingress.http("<METHOD> /<path>").ignore()`.
  Ignored routes never quarantine the candidate. Ask the user whether to ignore
  the health check, such as `GET /_status`.
- Rules apply in order. A `.map<R, C>(mapping)` rule passes its result on, and the
  first other rule that selects a response decides. Use
  `.compare<T>((reference, candidate) => boolean)` when equivalent responses need
  not be equal. Narrow a
  rule by request header with `.requestHeader("X-Synthetic", "true")`, by status
  with `.status(500)` or `.status((status) => status >= 500)`, and by response
  header with `.responseHeader("Content-Type", (type) => type?.startsWith("text/html") ?? false)`.
  Both sides share the request but select by their own responses, so prefer
  request headers and status over response headers that differ between the
  reference and the candidate. To
  compare only the status of errors whose bodies differ, declare
  `ingress.http("/").status(500).match<Text>(({ status }) => ({ status }))` first.
- Type each dependency call with `egress.http("<METHOD> <host>/<path>").match<Request>()`,
  so egress can pair the candidate's call with the reference's. Keep one script
  per dependency. Egress rules apply in declaration order, and a call no rule
  decides pairs by its exact path, query, and body. `match` takes an optional
  function that normalises the request, `map<R, C>` changes it before later
  rules, `compare<Request>((reference, candidate) => boolean)` pairs by route
  alone and checks the two, and `ignore()` leaves the reference's call unpaired.
- When the candidate reads, from one read-only endpoint, data that the reference
  read from another, declare that the call replaces the reference's with
  `egress.http(pattern).replaces<SourceRequest, SourceResponse>(source).using<Request, Response>((request, claims) => response)`.
  Each claim takes a source request, waits for the reference's equivalent call,
  and returns its response. `replacedBy(...targets).using((request, response, offers) => {})`
  splits one reference call into answers for several candidate calls.
- When the candidate may legitimately skip a call the reference makes, such as
  one whose data it already has, mark the endpoint
  `egress.http(pattern).optional().match<Request>()`. A reference call no
  candidate call matches then does not quarantine.
- Read hosts that differ between environments with `variable("NAME")` from
  `spectre`, such as `` `GET users.${variable("environment")}.example/v1/users` ``,
  and pass each value with `--script-variable=NAME=VALUE`.
- Normalise fields that differ legitimately, such as timestamps or ordering,
  rather than ignoring a whole route.

The types come from declarations in `spectre/schema/`:

- For protobuf payloads, put descriptor sets in `spectre/descriptors/` and run
  `spectre gen proto --descriptors-dir=spectre/descriptors --output=spectre/schema`.
- Otherwise write the declaration by hand from the reference's responses.

Every route a migrated node lists in `spectre/state.toml` needs a match or an ignore.
