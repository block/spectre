# Using SPECTRE

SPECTRE validates a service migration against real traffic. It runs the existing
service, the reference, and its replacement, the candidate, side by side and
compares what they do.

- The **ingress proxy** receives client requests. It sends each one to both
  services, returns the reference's response without waiting for the candidate,
  and compares the two responses.
- The **egress proxy** sits between the services and their dependencies. It
  forwards the reference's calls to the real dependency and records the
  responses. It answers each matching candidate call with the recorded response,
  so the candidate never reaches a dependency or makes a real write.
- A **mirror** is one running pair of proxies with their reference and
  candidate. `spectre proxy` runs one.
- The **SPECTRE server** collects the state of every mirror and the divergences
  they find. `spectre status` reads it.

When the candidate behaves differently from the reference, the mirror
**quarantines** it: it stops sending the candidate traffic until the mirror
restarts, and reports why to the server.

## Commands

| Command | Purpose |
| --- | --- |
| `spectre init` | Set a service checkout up for a migration from a template. |
| `spectre proxy` | Run the proxies in front of services that run elsewhere. |
| `spectre contain` | Block a candidate container's IP traffic, and redirect connections to local ports. |
| `spectre serve` | Run the SPECTRE server. |
| `spectre status` | List mirrors and divergences, or clear divergences. |
| `spectre state` | Describe and validate a migration state file. |
| `spectre next` | List the nodes to migrate next. |
| `spectre done` | Mark nodes migrated in the migration state. |
| `spectre gen` | Generate TypeScript schema declarations and the script API declaration. |
| `spectre skills install` | Install the agent skills that guide an LLM through a migration. |

Run `spectre <command> --help` for every flag of a command, with its default.

## Installing

Releases are published for Linux AMD64 and ARM64 as container images:

- `ghcr.io/block/spectre`
- `docker.io/blockossreleases/spectre`

The image contains the single `spectre` binary, with the proxies embedded, and
its entry point is `spectre`, so the same image runs any command. Commands
listen on localhost by default, so give their listen addresses `0.0.0.0` inside
a container.

`spectre --version` prints the version.

## Configuration

### Flags, environment variables, and files

Every flag can also be set from an environment variable named after it with a
`SPECTRE_` prefix, such as `SPECTRE_SERVER_URL` for `--server-url`. The only
exception is `--version`.

`--config=FILE` loads flag values from a TOML file. Keys are flag names without
the leading dashes, and command-line flags take precedence. Unknown keys are
rejected. The file also sets the [sockets](#sockets) the services are pointed at:

```toml
scripts-dir = "spectre/scripts"
schema-dir = "spectre/schema"
descriptors-dir = "spectre/descriptors"

[socket.egress]
policy = "pair"
protocol = "http"
reference = "unix:/sockets/egress-reference.sock"
candidate = "unix:/sockets/egress-candidate.sock"
```

A string value in the file may name an environment variable as `${NAME}` or
`$NAME`, which is replaced with its value, so one file serves every environment.
Naming a variable that is not set is an error. A value that needs a literal `$`
before a name takes it from a variable, as values are expanded only once:

```toml
[socket.db]
policy = "pair"
protocol = "mysql"
reference = "127.0.0.1:50070"
candidate = "127.0.0.1:50071"
target = "${DATABASE_WRITER}"
```

### Addresses

Flags and socket addresses that listen take `host:port`, or `unix:<path>` for a
unix socket. On Linux, `unix:@<name>` is an abstract socket. StatsD sockets take
the same forms for UDP and unix datagram sockets.

Flags that name a service take a URL with one of these schemes:

- `http` and `https`.
- `h2c`, for unencrypted HTTP/2.
- `http+unix:<socket>` and `h2c+unix:<socket>`, for a unix socket.

SPECTRE creates unix socket files readable and writable by their group.

### Sockets

The services reach their dependencies, databases, metrics agent and SPECTRE's
events, and the candidate reaches any of the pod's sidecars, through sockets
of the proxy. Set each as a `[socket.<name>]` table in the `--config` file:

```toml
[socket.egress]
policy = "pair"
protocol = "http"
reference = "unix:/spectre/reference/egress.sock"
candidate = "unix:/spectre/candidate/egress.sock"

[socket.egress.target]
"forecasts.example" = "http://127.0.0.1:50053"

[socket.db]
policy = "pair"
protocol = "mysql"
reference = "127.0.0.1:50070"
candidate = "127.0.0.1:50071"
target = "db.example:3306"

[socket.cache]
policy = "pair"
protocol = "redis"
reference = "127.0.0.1:50072"
candidate = "127.0.0.1:50073"
target = "rediss://cache.example:6379"

[socket.metrics]
policy = "pair"
protocol = "statsd"
reference = "unix:@spectre-statsd-reference.sock"
candidate = "unix:@spectre-statsd-candidate.sock"
target = "unix:@veneur.sock"

[socket.events]
policy = "pair"
protocol = "event"
reference = "127.0.0.1:50080"
candidate = "127.0.0.1:50081"

[socket.launchdarkly]
policy = "forward"
protocol = "launchdarkly"
candidate = "unix:/spectre/candidate/launchdarkly.sock"
target = "http+unix:@launchdarkly.sock"

[socket.datadog]
policy = "discard"
protocol = "http"
candidate = "unix:/spectre/candidate/datadog.sock"
```

`candidate` is the address the candidate connects to, and `protocol` is the
protocol of the socket's traffic. A socket's `policy` is one of:

- `pair`, which compares the candidate's traffic with the reference's, as
  its `protocol` does. The reference connects to `reference`, and only the
  reference's traffic goes on to `target`. Each protocol other than `redis`
  serves at most one paired socket:
  - `http`, for the services' dependency calls, as [Egress](#egress) describes.
    Its optional `target` is one URL for every host, or a table of URLs by host.
  - `mysql`, for a MySQL server at the `target` address, as [MySQL](#mysql)
    describes.
  - `redis`, for Redis servers at the `target` addresses, as [Redis](#redis)
    describes. It may pair several sockets, such as a primary and a replica.
  - `statsd`, for a metrics agent at the `target` address, as
    [StatsD metrics](#statsd-metrics) describes.
  - `event`, for background work, as [Events](#events) describes. It takes no
    `target`.
- `forward`, which relays the candidate's traffic to `target` as far as its
  `protocol` allows. Only `launchdarkly` forwards, for the candidate's feature
  flags: its flag reads, `GET` and `HEAD`, go on to the LaunchDarkly URL at
  `target`, including the long-lived flag stream. Its analytics events, any
  `POST`, are answered with 202 and dropped, so its flag evaluations are never
  reported as the service's. Any other method gets a 405.
- `discard`, which answers the candidate's traffic as its `protocol` does, and
  drops it. Only `http` discards: it answers every request with 200 and an
  empty JSON object, for sidecars such as a tracing agent.

A policy rejects the keys it does not take, and only `http` takes a table of
hosts as its `target`. Point the candidate at its sockets
through the environment variables that name its dependencies' and sidecars'
sockets, since a candidate that reaches a sidecar uses it as the service.
Addresses take the forms in [Addresses](#addresses). The proxy compares none
of the traffic of forwarded and discarded sockets.

### Logging

Logs default to info-level, colorized text on stderr. Use `--log-level=debug|info|warn|error`
to change the minimum level.

`--log-json` writes JSON logs shaped by a JSON template, so SPECTRE's own logs can look like
the service it stands in for. `--log-json=DEFAULT` uses
`{"time": "<time>", "level": "<level>", "msg": "<msg>"}`. Placeholders are `<msg>`,
`<level>`, `<time>` and `<attrs>`; other values are written as given. Without `<attrs>`,
attributes go at the top level:

```sh
--log-json='{"ts": "<time:unixms>", "severity": "<level:debug=DEBUG,info=INFO,warn=WARNING,error=ERROR>", "message": "<msg>"}'
```

- `<level:LEVEL=NAME,...>` maps slog levels to the service's names. A level between two
  names uses the lower one, and names that are all integers are written as numbers.
- `<time:FORMAT>` takes a Go time layout or `rfc3339`, `rfc3339nano` (the default), `unix`,
  `unixms` or `unixns`.

SPECTRE's own lines carry `spectre.subsystem` set to `mirror`, `ingress`,
`egress` or `health`.

## Setting a service up

`spectre init --template=NAME [DIR]` renders a template into the `spectre`
directory of a service checkout, which defaults to the current directory. A
template repository holds one template per top-level directory. It is a local
directory or a git source, such as `git+ssh://github.com/org/repo`, passed with
`--template-repo`. A custom binary can set a default repository.

- `--var=NAME=VALUE` sets a template variable. Write a list comma-separated.
  `spectre_version` defaults to the version of the running binary.
- `--force` renders over an existing `spectre` directory, overwriting the files
  the template writes.

A template may check its variables before anything is written, and stop with an
error.

## Running a mirror with `spectre proxy`

`spectre proxy` runs the ingress and egress proxies and reports the mirror to the
SPECTRE server. It never starts the services, so the candidate and reference run
on their own, such as in other containers of the same pod. Set where clients
reach the services as an `[ingress.<name>]` table in the `--config` file, with
the `listen` address and the `reference` and `candidate` URLs that ingress sends
their requests on to. Give each service the matching address of a paired
[socket](#sockets) as its dependency proxy. Any address may be a unix socket in
a shared volume:

```sh
spectre proxy \
  --config=spectre.toml \
  --health-listen=0.0.0.0:8081 \
  --server-url=... --service=... --environment=... --revision=...
```

```toml
[ingress.api]
protocol = "http"
listen = "0.0.0.0:8080"
reference = "h2c+unix:/sockets/reference.sock"
candidate = "h2c+unix:/sockets/candidate.sock"

[socket.egress]
policy = "pair"
protocol = "http"
reference = "unix:/sockets/egress-reference.sock"
candidate = "unix:/sockets/egress-candidate.sock"
```

Only `http` serves an ingress, and at most one. The candidate's URL and egress
address must be a loopback IP or a unix socket. Without an ingress, clients
reach the services some other way, and without a paired socket, the services
call no HTTP dependencies through the proxy. No two of the proxy's ingresses
and sockets may listen on the same address.

Ingress accepts HTTP/1 and unencrypted HTTP/2.

`--health-listen` serves `/livez`, and `/readyz` once both proxies are ready,
over TCP so a kubelet's HTTP probes can reach them. `--egress-health-listen` serves
`/livez`, and `/readyz` once the egress proxies of every protocol, including
MySQL, are ready.

`--candidate-max-in-flight` (64 by default) limits the candidate requests that
run at once, for ingress and for egress each. Beyond it the candidate is quarantined.
A candidate's open [event](#events) run streams do not count toward it.

HTTP bodies that the proxies hold are spooled: kept in memory, then moved to
disk once memory runs out. These are the candidate's copy of each ingress
request body, the reference responses that egress replays to the candidate, and
the responses that ingress compares. A slow candidate therefore never delays
the reference, and egress replays responses of any size, such as large
downloads.

- `--spool-memory-bytes` (32 MiB by default) limits the bytes in memory across
  all bodies.
- `--spool-stream-memory-bytes` (4 MiB by default) limits the bytes one body
  keeps in memory, so a single large body cannot use up the shared memory. A
  body beyond it moves to disk.
- `--spool-disk-bytes` (1 GiB by default) limits the bytes on disk. A body
  beyond it quarantines the candidate.
- `--spool-dir` is where spool files go, the system temporary directory by
  default. Each file is deleted as soon as it is created, so its space returns
  once the body is no longer needed, or when the proxy exits.

Containers running as different users connect to the shared sockets through
the pod's shared `fsGroup`. A candidate that creates its own listening socket
must make it group-writable too.

### Containing a candidate container

A candidate in its own container must reach dependencies only through its
egress socket. Run it as a user of its own, and run `spectre contain
--candidate-uid=<candidate uid>` in an init container with root and
`NET_ADMIN`. It installs Linux packet filter rules that reject that user's
IPv4 and IPv6 traffic, including loopback and DNS, since the pod's containers
share one network. Replies on connections other containers open to the
candidate still pass, and unix sockets are unaffected. Running it again
replaces the rules.

Some clients cannot use a unix socket, such as Java services' MySQL
connections, which always reach the database's host on port 3306. Add
`--redirect=UID:PORT=LOCAL_PORT` to send a user's TCP connections to `PORT`,
on any address, to `LOCAL_PORT` on loopback instead. Repeat it for each user
and port. To send the reference's and candidate's MySQL connections to the
MySQL socket's listeners, at `127.0.0.1:50071` and `127.0.0.1:50070`:

```
spectre contain --candidate-uid=1002 \
  --redirect=1002:3306=50071 \
  --redirect=1000:3306=50070
```

The contained user reaches a local port only through its own redirects, so
the candidate cannot reach the reference's listener. Redirects run before any
other address rewriting in the pod, such as a service mesh's, so a redirected
connection never reaches it. Run the proxy as a user that no redirect names,
or its own connections to the database are redirected back to it. Redirecting
uid 0 is refused.

## What a mirror does

### Ingress

Ingress is ready once the reference and candidate both accept connections and
its comparison schema is set up. With `--reflection`, the default, it loads both
services' protobuf descriptors with gRPC reflection and requires them to match.
Disable it with `--no-reflection` to compare using only `--descriptors-dir`.

Until it is ready, ingress answers every request with 503, so no request
reaches the reference without being mirrored. A candidate that accepts nothing
within `--candidate-startup-timeout` (5m by default) is quarantined, as is one
whose schema cannot be set up, for example because its descriptors differ from
the reference's. Ingress then stays unready.

Clients always receive the reference's response. Each pair of responses is
compared as the [comparison scripts](#comparison-scripts) describe. Without a
script rule, a response is decoded by its content type. A request no
rule covers, whose content type is not JSON, protobuf, or gRPC, quarantines the
candidate unless it is a Connect GET.

SPECTRE cannot yet compare streaming RPCs. The first streaming RPC request that
no script rule ignores quarantines the candidate as `unable`, and only the
reference receives it.

### Egress

The egress proxy forwards each reference service's dependency calls to
the real upstream and records the responses. A service sends each call to its
address of the paired `http` [socket](#sockets) with the dependency's host name
in the `Host` header. Map each dependency host to its real URL in the socket's
`target` table:

```toml
[socket.egress.target]
"forecasts.example" = "http://127.0.0.1:50053"
```

A host may be a glob, such as `"*.example"`, where `*` also matches dots. A host takes the first entry, in pattern order,
that matches it. A reference call to a host no entry matches gets a `502`. A
`target` string, such as `target = "http+unix:@egress.sock"`, sends every host
to one URL.

Egress pairs a candidate call only with a reference call made for the same
mirrored request. Ingress gives every request an ID, and adds it to the
copies the reference and candidate receive as a `spectre_request_id` member of
the W3C `baggage` header. A request that ingress does not mirror, such as one
on a route of a `pending` node, gets an ID too, which only the reference receives. Both services must pass `baggage` on from each request
to the dependency calls they make for it, as OpenTelemetry's `baggage`
propagator does. Egress removes the member before a call reaches a dependency,
and ingress replaces any that a client sends. MySQL statements carry the ID in
a comment instead, as [MySQL](#mysql) describes. A shadowed run of background
work has an ID too, its run ID, which both services pass on in the same way, as
[Events](#events) describes.

A candidate call without a request ID gets a `502` and quarantines the candidate
as `pairing`, as does one whose ID is malformed. A reference call with the ID of
a request that ingress did not mirror belongs to no mirrored request, and so
does one without an ID, such as a call for background work that is not
shadowed. Either is forwarded but never paired, so it never quarantines. MySQL
statements are the exception: a reference statement without an ID quarantines
the candidate, as [MySQL](#mysql) describes.

Scripts say how dependency calls pair with rules, `egress.http(pattern)` followed by
one action, where `pattern` is `<METHOD> <host>/<path>` as `net/http`'s `ServeMux`
reads it. Rules apply in declaration order: a `map` rule changes the call and
passes it on, and the first other rule that selects the call decides how it pairs.
A call that no rule decides pairs as `match()` does: an RPC method's calls by
their input message, and any other call by its exact path, query string, and body
compared as `Bytes`. Types come from `--schema-dir`; descriptors are only needed
for protobuf traffic. A candidate call waits up to `--match-window` (5s by
default) for an equivalent reference call and receives its recorded response. A candidate call
without a match gets a `502` and quarantines the candidate, which stops all later
candidate traffic in both directions until the process restarts.

A candidate call that waits the whole of `--match-window` without a match is
compared with the reference's unmatched calls to the same endpoint for the same
mirrored request:

- With exactly one, the two requests are compared after normalising, and the
  candidate is quarantined as `divergent`. The reason lists the paths where the
  requests differ and how, as for [response differences](#quarantine), and never
  their values. That reference call is then not reported as left out.
- With none, the candidate is quarantined as `unmatched`.
- With several, the candidate is also quarantined as `unmatched`, and the reason
  says how many there were. SPECTRE does not guess which one the candidate meant.

Calls that a `compare` rule decides are never compared this way, because they
pair by route alone.

The actions are:

| Action | Meaning |
| --- | --- |
| `optional()` | Before an action: a reference call that no candidate call claims expires without quarantining, as below. |
| `map<R, C>((request, side) => request)` | Decodes the reference's calls as `R` and the candidate's as `C`, maps each, and applies the later rules to what it returns. |
| `match<T>(normalise?)` | Decodes calls as `T`, `Text`, or `Bytes`, and pairs them by the request, or by what `normalise` returns. |
| `compare<T>(check)` | Pairs calls by the rule's pattern alone, then quarantines the candidate as `divergent` unless `check(reference, candidate)` returns true. |
| `ignore()` | Forwards the reference's calls without pairing them. A candidate call that the rule selects quarantines the candidate as `unmatched`. |
| `replaces<S, U>(...sources).using<T, R>(combine)` | Answers the candidate's calls from the reference's calls to the sources. |

```ts
import { egress } from "spectre";
import type { SearchRequest } from "search";

// The candidate may send its query in any case.
egress.http("POST search.example/search.SearchService/Find").match<SearchRequest>((request) => ({
  ...request,
  query: request.query.toLowerCase(),
}));
// The candidate may page differently, so only the route pairs, and a check decides.
egress.http("POST search.example/search.SearchService/List").compare<SearchRequest>(
  (reference, candidate) => reference.query === candidate.query,
);
egress.http("GET search.example/metrics").ignore();
```

An endpoint whose requests have no schema, such as object storage uploads, can
match as `Text` or `Bytes`. Its calls then pair by their exact path, query
string, and body. `Text` compares the body as text, up to
`--comparison-max-body-bytes`. `Bytes` compares it by its size and SHA-256
digest at any size, without holding it in memory. Bodies are compared after
removing a `gzip` or `aws-chunked` `Content-Encoding`, so S3 uploads whose
chunk signatures differ still pair. Other encodings fail to decode. A pattern's
wildcards only select the endpoint:

```ts
import { egress, type Bytes, type Text } from "spectre";

egress.http("PUT objects.example/{key...}").match<Bytes>();
egress.http("POST search.example/query").match<Text>();
```

Functions receive these calls as `TextRequest` or `BytesRequest` from
`spectre.http`, with `path`, `query`, and `body` members. A `Bytes` body is
`{ size, sha256 }`.

A candidate call that gives up before it is answered, for example because its
own client timed out, also quarantines the candidate, whether or not it matched a
reference call. Giving up before a match is `unmatched`, without comparing requests, and giving up later, such
as while waiting for the reference's response, is `unable`.

A reference call for a mirrored request that no candidate call matches within
`--match-window` also quarantines the candidate, because the candidate left it
out.

When the candidate legitimately makes fewer calls to an endpoint than the
reference, for example because it reads data the reference fetched again from a
cache or a session, mark the endpoint `optional()`. A reference call to it that
no candidate call matches within `--match-window` then expires without
quarantining, and the mirror logs `Candidate left out an optional reference
request` with its route. Candidate calls to the endpoint still pair with
reference calls as usual, and one with no match still quarantines. `optional()`
comes before a deciding action such as `match` or `compare`. A map rule cannot be
optional; put `optional()` on the later rule that decides how the mapped calls pair:

```ts
egress.http("POST users.example/users.UserService/ListUsers").optional().match<ListUsersRequest>();
```

When the candidate asks a dependency for data the reference read from another of
its endpoints, declare that the candidate's call `replaces` the reference's calls
to the source endpoints. `using` takes one function, which gets the candidate's
request, decoded as `T`, and one claim for each source. A claim takes the
request to the source that the reference made, as the source's own rule declares
it, waits for the reference's equivalent call, and returns its response decoded
as `U`. The function returns the answer, an `R`. Each source must have a rule,
which `replaces` adds as `match<S>()` if the script declares none. A claimed
reference answers nothing else, so a candidate call to the source that
the replacement claimed finds no reference. A call whose claim finds no reference
within `--match-window` gets a `502` and quarantines the candidate, as does one
whose source reference failed or did not succeed. A source that is a `compare`
rule is checked as a candidate call to it would be.

```ts
import { egress } from "spectre";
import type { GetUserRequest, GetUserResponse, ListUsersRequest, ListUsersResponse } from "users";

egress.http("POST users.example/users.UserService/ListUsers").match<ListUsersRequest>();
egress
  .http("POST users.example/users.UserService/GetUser")
  .replaces<ListUsersRequest, ListUsersResponse>("POST users.example/users.UserService/ListUsers")
  .using<GetUserRequest, GetUserResponse>((request, claims) => {
    const reference = claims[0]({ ids: [request.id] });
    return { user: reference.users.find((user) => user.id === request.id) };
  });
```

The answer is bare protobuf or HTTP JSON in the request's format. Replace only
read-only endpoints, because the candidate's call is never sent.

### MySQL

Add a paired `mysql` [socket](#sockets) to proxy the MySQL server at its
`target` as well. The reference connects to its `reference` address and the
candidate to its `candidate` address, both without TLS. Both must be on a
loopback address or a unix socket.

Both listeners accept any user and password with `mysql_native_password`, so
services need no secret and no TLS to reach them. The proxy connects each
reference connection to the server as `--mysql-upstream-user=USER`, with the
password in `--mysql-upstream-password-file=FILE`. The file is read for every
connection, so it can be rotated.

The server's own error, such as access denied, is the reference's answer.
Because the reference listener connects any client with the proxy's
credentials, only the reference may be able to reach it.

Set `--mysql-upstream-ca=FILE` to connect to the server with TLS. The proxy
verifies that the server's certificate chains to an authority in the PEM file,
but not the host name, because services often reach a database by an alias.

Once a reference connection logs in, the proxy relays it to the server packet
by packet. Every command reaches the server, including pings, prepared
statements and session resets, and replies stream back as the server sends
them. Pairing a reply, including any script that splits it, happens after the
reference has it and never delays the connection's next reply. The connection to the server uses the reference's database, collation
and protocol features, such as found rows and multiple statements, and the
listener reports the server's version. The listener offers no TLS,
compression or query attributes.

The listener reports its own thread ID for each connection, so a `KILL` or
`KILL QUERY` of that ID is sent with the server's thread ID instead, without
its comments. The reported IDs start at 3000000000, and one the proxy no longer knows gets
`Unknown thread id`. A `KILL` of a server thread ID, such as one read with
`CONNECTION_ID()`, is sent unchanged. Changing the user of a connection is
refused, because the proxy always connects with its own credentials.

Candidate commands never reach the server. Each candidate text statement is
answered with the reply that the reference got for the same statement in the
same default database: its rows, its affected rows and insert ID, or its error.
A candidate that repeats the reference's writes and transaction statements is
therefore answered without writing anything.

Statements are the same when they parse alike. Comments, spacing, keyword case,
quoting and optional keywords such as `AS` do not matter, so request tags such
as `-- speleo-trace-id=...` or sqlcommenter comments do not stop statements from
pairing. Every value matters, and so do optimiser hints (`/*+ ... */`). The text
in executable comments (`/*! ... */`) is part of the statement whatever version
it names. A statement the parser does not understand is not followed, and
quarantines the candidate as `unable`. An optimiser hint that the parser does not know, such as `INDEX(t i)` or
`NO_ICP`, still counts, but only as written: statements pair when their unknown
hints are the same words, whatever the spacing between them. Double-quoted text is read as a string, as it is unless `ANSI_QUOTES` is
set.

A connection's default database is the one it connected with, or the last one
it selected with `USE` or the select database command. The proxy answers the
candidate's selections itself, and follows the reference's once the server
accepts them. Selections are not paired.

`SET` statements only change session state, so they are not paired either, and
need no request ID. Neither are transaction starts, `BEGIN` and `START
TRANSACTION`, which drivers send themselves. The proxy accepts the candidate's
itself, and forwards the reference's. A `SET` that changes a global setting,
such as `SET GLOBAL` or `SET PERSIST`, quarantines the candidate as `unable`,
because a service's own account rarely may change the server's settings.

Instead, the proxy follows each connection's session, as the server would, and
pairs statements by the session they run under as well as by their text. That
context holds the connection's settings and the user variables it set. The two services may set up their sessions with different
statements, in different commands, as long as they reach the same settings. A
candidate that runs a statement under another `time_zone` or `sql_mode`, for
example, does not match the reference's. Only settings that change what a
statement does or returns are compared. Settings that change how the connection
is run, how the server plans a statement, when it times out, or what `SHOW` and
`EXPLAIN` print are not, such as `wait_timeout`, `optimizer_switch`,
`max_execution_time` or `explain_format`. A `SET` of a setting that is neither
compared nor ignored makes that setting unknown. So does a `SET` of a setting
whose value otherwise comes from the statements run or the time, such as
`timestamp` or `insert_id`, until it is set back to `DEFAULT`.

The context also holds the characteristics of the transaction a statement runs
in, or of the next transaction outside one: its isolation level, whether it is
read only, and whether it started `WITH CONSISTENT SNAPSHOT` under `REPEATABLE
READ`, the only level at which the server takes a snapshot. They come from
`START TRANSACTION`, `SET TRANSACTION`, and the `transaction_isolation` and
`transaction_read_only` settings, with or without a scope, so a candidate that
starts its transactions with other options than the reference does not match.
A `SET TRANSACTION`, or one of those settings written as `@@transaction_isolation`
with no scope, holds only for the next transaction. Written without `@@`, it
changes the session.

Each setting holds the type of its values: a boolean, an integer, one of its
names, a list of SQL modes, or a time zone, which is the system's, an
offset in minutes or a name. A user variable holds an integer, a decimal, a
double or a string, tagged with its type, or null. A string also holds the
collation it was assigned in, which the server compares it in after the
connection's collation changes. A value that the server would
reject makes the setting unknown, such as an integer or boolean written as a
string other than `'ON'` or `'OFF'`, a name with spaces around it, an offset
beyond `-13:59` or `+14:00`, or a character set or collation that the server
does not have. The server finds named time zones without regard to case, so
names that differ only in case match.

A session starts from the server's own settings and the character set and
collation that the client named when it connected. The proxy reads the server's
settings with `SHOW SESSION VARIABLES` when a connection starts, unless it read
them less than a minute before, and again once a reference changes a global
setting or creates, alters or drops a database. A session keeps the settings it
started from. A session reset returns it to the server's settings, whose
character sets are the server's global ones rather than the client's. A reference `SET`
changes the session only if the server accepts it, and every value of a `SET`
is worked out before any is assigned, as the server does. The proxy works out
literals, `DEFAULT`, reads of settings and user variables, and `CONCAT`, so
`SET sql_mode = CONCAT(@@sql_mode, ',STRICT_ALL_TABLES')` is followed. A setting
or user variable given any other value, such as a function call, becomes unknown
on that connection. So does a user variable given a NULL that the server types as
a string, such as an unset variable, a `NULL` setting or a `CONCAT` of `NULL`,
and a `CONCAT` of strings that two user variables, or two settings, hold in
different collations. An integer setting given a value outside its range takes the
nearest value in range, rounded as the server rounds it. `SET max_join_size`
turns `sql_big_selects` off, unless it sets the largest size. `SET CHARACTER SET` gives the connection the default database's
character set and collation, as the proxy last read them. For a database
created since then, they become unknown. `SET NAMES DEFAULT` and
`SET CHARACTER SET DEFAULT` use the server's global `character_set_client`. A
candidate `SET` of a variable that the server does not have gets the server's
error, `Unknown system variable`, and assigns nothing. A component's variable,
such as `validate_password.length`, is never treated as missing. A later statement
whose context holds an unknown setting quarantines the candidate as `unable`,
naming the setting. If the proxy cannot read the server's settings, every
setting is unknown.

A settings read selects only system variables and constants from no table, such
as `SELECT @@session.transaction_isolation` or a pool's `SELECT 1`. The
constants may be integers, `NULL`, or quoted ASCII strings. Each client stack
reads its own settings, so settings reads are not paired and need no request
ID. A reference settings read is only forwarded.

The proxy answers a candidate settings read from the candidate's session, with
the values and column descriptions that the server would give. With the server's
settings, the proxy reads every system variable as a client reads it, each
database's character set, and the server's character sets and collations. A
setting that the session does not follow reads as the server's value from that
time. `character_set_database` and `collation_database` follow
the default database. A read under `sql_select_limit = 0` returns no rows, as
the server's does. A read of a variable that the server does not have gets
the server's error, `Unknown system variable`.

These candidate reads quarantine the candidate as `unable`, naming the setting:

- A read of a global value, such as `@@GLOBAL.time_zone`.
- A read of a component's variable, such as `@@validate_password.length`.
- A read with an optimiser hint, such as `SET_VAR`, which changes settings for
  that statement alone.
- A read of a setting whose value comes from the statements run or the time,
  such as `@@timestamp` or `@@identity`.
- A read of a named time zone that the candidate set, unless it is the server's
  default, because the server spells a zone as it first loaded it.
- Any read while the results are in `ucs2`, `utf16`, `utf16le` or `utf32`, or
  while `character_set_results` is `NULL` and the connection's character set is
  one of them.
- A read whose column name or value is not ASCII, or whose column name is longer
  than 256 bytes.
- A read of an ignored setting after the candidate set it, such as
  `@@wait_timeout` after `SET wait_timeout = 10`.
- A read of an unknown setting, or any read while the connection's character
  set settings or `sql_select_limit` are unknown.
- Any read when the proxy could not read the server's settings.

A command may hold several statements, separated by `;`. Each statement pairs
on its own, with the command's request ID, so one service may send together
what the other sends apart, in any order. As with the server, the candidate may
send several statements only once it has turned them on, when it connects or
with the set option command. The server runs no statement after one that fails,
and neither does the candidate: it gets the same error.

The proxy reads each statement under the SQL mode of its connection when it
runs, as the server does, so `ANSI_QUOTES`, `PIPES_AS_CONCAT`,
`NO_BACKSLASH_ESCAPES` and `HIGH_NOT_PRECEDENCE` change how it reads. A
statement that changes `sql_mode` changes how the rest of its command reads.
While `sql_mode` is unknown, the proxy reads each command in the default mode
and in all four modes together. A statement that reads differently in the two
cannot be followed, so it quarantines the candidate as `unable`, whichever side
sends it.

The candidate can send only text statements, ping, select a database, reset
the connection, and turn multiple statements on or off. A reset gets an OK, and
returns the candidate's session to a fresh one's, as a reference's does. A
prepared statement, a column listing, or any
other command gets an error and quarantines the candidate as `unable`, with the
route `command`. So do the statements the proxy cannot follow: `PREPARE`,
`EXECUTE` and `DEALLOCATE`, `COMMIT` or `ROLLBACK` with `AND CHAIN` or
`RELEASE`, any `COMMIT` or `ROLLBACK` while `completion_type` is not
`NO_CHAIN`, a savepoint statement with autocommit turned off before the
transaction's first statement, and a statement other than `SET` that assigns a
user variable, such as `SELECT id INTO @n`, `SELECT @n := 1`, or a `CALL` that
passes one. Stored functions and triggers can also assign user variables; the
proxy cannot see those assignments. DDL, including temporary tables, and
statements that need administrative privileges, such as `GRANT`, `CREATE USER`
or `FLUSH`, quarantine too, because a service's own account rarely may run
them. `KILL QUERY` and `LOCK TABLES` need no such privilege, so they pair as
usual. The reference's reach the server, and quarantine
the candidate the same way, because no candidate statement can match them.
The candidate's `SHOW VARIABLES` is refused and quarantines it as `unable` too,
because the proxy cannot answer it. The reference's is only forwarded, as its
settings reads are, because the proxy never pairs them.
The proxy refuses a candidate's `SET TRANSACTION` inside a transaction, and a
savepoint statement that names no savepoint of the transaction, with the
server's errors 1568 and 1305.
Reference pings and other commands are only forwarded. So are stored procedure
calls, whose results do not match their statements, and `LOAD DATA LOCAL
INFILE`, which offer the candidate nothing to match. A statement that fails part
way through its rows offers its error.

Statements pair only with statements of the same mirrored request. Both
services must copy the `spectre_request_id` from each request's `baggage` into a
comment on every statement they send for it. The proxy finds the ID by its
`srid_` prefix, so it may stand alone, as in `/* srid_... */`, or be any tag's
value, as in `-- speleo-trace-id=... spectre_request_id=srid_...` or a
sqlcommenter comment such as `/*spectre_request_id='srid_...'*/`. A word that
starts with `srid_` but is not a valid ID counts as a malformed ID. The comment
may be anywhere in the statement, but not in a string, a quoted name, an
optimiser hint or an executable comment. The server receives the comment
unchanged, and ignores it.

A transaction belongs to one request. A statement without a request ID that runs
inside a transaction belongs to the request that the transaction's other
statements name, so a `COMMIT` or `ROLLBACK` that a driver sends itself still
pairs. A `COMMIT` or `ROLLBACK` that ends a transaction in which no statement
named a request is not paired and needs no ID, so a driver can end an empty
transaction itself. Neither is a `COMMIT`, a `ROLLBACK` or a savepoint statement
outside any transaction. A transaction's ending pairs by whether it commits or
rolls back, whatever statement ends it, so a `SET autocommit = 1` or a `BEGIN`
that commits the open transaction pairs with a `COMMIT`. A savepoint statement
pairs by what it does and by the savepoint's depth in the transaction, so client
stacks may name their savepoints differently. Work in a transaction of no request on either side
still goes unmatched. Whether statements run in a transaction is still compared,
because the first paired statement of a transaction pairs only with the first of
another. A statement that names another request than the rest of its
transaction, as one left open on a pooled connection would, quarantines the
candidate as `pairing`, even a `SET` statement. A connection reset, which a pool
may send between requests, ends the connection's transaction and turns
autocommit back on, so a statement after it never takes the ID of a statement
before it.

A candidate statement without a request ID gets an error and quarantines the
candidate as `pairing`, as does one whose ID is malformed or that names
different IDs. A reference statement without a valid request ID still reaches
the server, but no candidate statement can pair with it, so it quarantines the
candidate as `pairing` too. A reference statement with the ID of a request that
ingress did not mirror reaches the server and pairs with nothing, without
quarantining, so a service can migrate one route at a time. Only statements that are not paired need no ID:
`SET` statements, settings reads, transaction starts, endings of transactions
that belong to no request, database selections, and statements that scripts
ignore. A malformed ID quarantines the candidate even on one of these.

Scripts say how statements pair with rules of the form
`egress.mysql(pattern)` and one action, as the contract in
`docs/script-rules.md` describes. The pattern is any one statement, with `?` in
place of each value, and a statement matches it when the two normalise alike:
values, comments, spacing, case and quoted names do not matter, but optional
keywords such as `ASC` do. Rules apply in the order they are written. A `map`
rule passes its result on to the later rules, and the first other rule that
matches a statement decides it. A statement that no rule decides pairs exactly,
as `match()` does.

Rules read and return a statement as `{ database, statement, values }`: the
default database it runs in, its text as sent, and its literal values in the
order they are written, as text with `null` for NULL.

A service may run statements outside any request, such as those Rails runs
while it starts. A script lets the reference run one with
`egress.mysql(pattern).ignore()`. A reference statement that matches it reaches
the server and is never paired, with or without a request ID. A candidate
statement that matches it has no reference reply to answer it, so it quarantines
the candidate as `unmatched`, unless SPECTRE answers it itself, as it does a
read of settings.

Rails, for example, checks its tables and pending migrations while it starts:

```ts
import { egress } from "spectre";

const tables = "SELECT table_name FROM information_schema.tables WHERE table_schema = database()";
const named = `${tables} AND table_name = ? AND table_name IN (${tables})`;
egress.mysql(tables).ignore();
egress.mysql(named).ignore();
egress.mysql(`${named} AND table_type = ?`).ignore();
egress
  .mysql("SELECT schema_migrations.version FROM schema_migrations ORDER BY schema_migrations.version ASC")
  .ignore();
```

A reference statement that carries a request ID may still be one the candidate
legitimately never runs, such as the schema lookup Rails makes the first time a
process uses a model. Mark it `egress.mysql(pattern).optional()`, followed by
the rule's action, such as `match()`. A reference statement that matches it and
that no candidate statement claims within `--match-window` then expires without
quarantining, and the mirror logs `Candidate left out an optional reference
request` with its route. Candidate statements still pair with reference
statements as usual, and a candidate statement with no match still quarantines:

```ts
egress.mysql("SHOW FULL FIELDS FROM users").optional().match();
```

The other actions change how the statements a rule matches pair:

- `map(mapping)` rewrites a statement before the later rules and pairing see
  it. The mapping receives the statement and the side it ran on, `"reference"`
  or `"candidate"`, and returns a statement. The returned text is parsed again,
  so its values are those it writes, and it must be one statement. A statement
  that fails to map or parse cannot be answered, and quarantines the candidate as
  `unable`. Replies are not mapped.
- `match(normalise)` pairs the matched statements by what `normalise` returns for
  each, instead of the exact pairing: its database, the statement's pattern and
  its values. Without `normalise`, they pair exactly.
- `compare(check)` pairs the matched statements by database and pattern, whatever
  their values, then calls `check(reference, candidate)`. When it returns false
  the candidate is quarantined as `divergent`, and a throw quarantines it as
  `unable`. The candidate still gets the reference's reply.
- `ignore()` is as above.

```ts
import { egress } from "spectre";

// A candidate that limits a lookup the reference does not is mapped to the reference's statement.
egress
  .mysql("SELECT data FROM users WHERE id = ? LIMIT ?")
  .map((statement) => ({ ...statement, statement: statement.statement.replace(/ LIMIT \d+/, "") }));

// Statements that differ only in a timestamp pair.
egress
  .mysql("SELECT id FROM events WHERE created_at > ? AND kind = ?")
  .match((statement) => ({ ...statement, values: [null, statement.values[1]] }));

// Statements pair whatever their ID, and a check says which candidate statements are accepted.
egress
  .mysql("SELECT id FROM events WHERE id = ?")
  .compare((reference, candidate) => candidate.values[0] === reference.values[0]);
```

Each reference statement answers one candidate statement of the same request.
A candidate statement that no reference statement matches within
`--match-window` gets an error, and quarantines the candidate as `unmatched`, as
does a reference statement that no candidate statement claims. As for HTTP
calls, a candidate statement with exactly one unclaimed reference statement of
the same request and route, which is the same statement with other values, is
compared with it instead, and quarantines the candidate as `divergent`. The reason lists the paths where what the two
statements pair by differs, such as `$.key.statement` or
`$.context.settings.time_zone.minutes`, and never their values.

Scripts normalise the context with the `Context` type of `spectre.mysql`. For
example, to ignore the time zone:

```ts
import { field } from "spectre";
import type { Context } from "spectre.mysql";

field<Context, "settings">(({ time_zone, ...settings }) => settings);
```

A transaction's statements pair with one reference transaction's statements. A
transaction runs from `BEGIN` or `START TRANSACTION` to `COMMIT` or `ROLLBACK`,
or, with autocommit turned off, from the first statement that reads or writes a
table to the next commit or rollback. The first statement of a candidate transaction pairs only with the
first statement of a reference transaction, never with one outside a
transaction, and so chooses that transaction. Every later statement of the
candidate transaction pairs only with the chosen transaction's statements. Two requests that run the same statement in their own
transactions, such as a read of rows that only one of them has written, each get
their own transaction's reply. A candidate transaction must therefore start with
the same statement as the reference transaction it mirrors.

The proxy checks its view of each reference connection against the server's.
After each reference command, it compares whether a transaction is open,
whether autocommit is on, and whether the transaction is read only with what
the server reports. When they differ, the proxy takes the server's view, and
quarantines the candidate as `unable` with `session model disagrees with the
server`. Statements that commit implicitly, such as DDL inside a transaction,
do this.

When the candidate reads the same data with different statements, for example
one JOIN where the reference ran a statement per row, a script can declare that
the candidate's statements replace the reference's. Each statement is a
`SELECT` pattern with `?` in place of each value. A statement that matches a
pattern of a replacement and that no other rule decides pairs by pattern and
values, whichever side runs it, so the candidate can still run one of the
reference's statements unchanged. Statements that match no pattern pair as
before.

A reference pattern may select `*` or `t.*`, as Rails' `find_by` does, because
its reply names the columns. `t.*` selects the reply's columns of the table the
statement calls `t`, and `*` every column, each leaving one column for each named
column after it. SPECTRE builds the replies to candidate statements, so a
candidate pattern must name its columns.

Scripts see values and rows as text, with `null` for NULL. A row's fields are
named as MySQL names the reply's columns: by each column's `AS` name, or by the
column's own name, so `o.id` is `id`. A pattern that gives two columns the same
name, as a self join can, fails to load until `AS` renames one. A reply whose
`*` selects two columns of the same name is not split, and its claim throws. One
side has a single statement, and that decides where `using` runs:

- `egress.mysql(candidate).replaces(...references).using(combine)` replaces the
  reference's statements with one candidate statement. `combine` runs for each
  candidate statement that matches the rule. It receives the statement, as
  described above, and one claim per reference statement. A claim waits for the
  reference statement with the values it is given, as a candidate statement
  would, and returns its rows. `combine` returns the candidate's rows.
- `egress.mysql(reference).replacedBy(...candidates).using(split)` replaces one
  reference statement with the candidate's statements. `split` runs for each
  reference statement that matches the rule. It receives the statement, its
  rows, and one offer per candidate statement. An offer saves the rows given
  last as the reply to the candidate statement with the values given before
  them.

A reference statement is optional when a rule that matches it says so. A split's
replies, which the candidate may leave unclaimed, are optional when the split's
own rule or the rule matching their pattern says so.

Type arguments name each statement's rows: one on `egress.mysql` for the rule's
own statement, and a tuple with one row type per pattern on `replaces` or
`replacedBy`. Without them, rows are `Row`, a record of text or `null`. Row types may only
hold `string` and `null` fields, and a tuple must have one type per statement.
SPECTRE does not check a row type's fields against its statement's columns.

```ts
import { egress } from "spectre";

interface Order { id: string; label: string }
interface Item { id: string; sku: string | null }
interface OrderItem { id: string; label: string; item: string | null; sku: string | null }

const orders = "SELECT id, label FROM orders WHERE merchant_id = ? ORDER BY id";
const items = "SELECT id, sku FROM items WHERE order_id = ? ORDER BY id";
const join = `SELECT o.id, o.label, i.id AS item, i.sku FROM orders o
              LEFT JOIN items i ON i.order_id = o.id WHERE o.merchant_id = ? ORDER BY o.id, i.id`;

// The reference reads the orders, then each order's items; the candidate joins them.
egress
  .mysql<OrderItem>(join)
  .replaces<[Order, Item]>(orders, items)
  .using(({ values: [merchant] }, [ordersOf, itemsOf]) => {
    const rows: OrderItem[] = [];
    for (const order of ordersOf(merchant)) {
      const found = itemsOf(order.id);
      if (found.length === 0) rows.push({ ...order, item: null, sku: null });
      for (const item of found) rows.push({ ...order, item: item.id, sku: item.sku });
    }
    return rows;
  });

// Or the other way around: the reference joins, and the candidate reads each order's items.
egress
  .mysql<OrderItem>(join)
  .replacedBy<[Order, Item]>(orders, items)
  .using(({ values: [merchant] }, rows, [ordersOf, itemsOf]) => {
    const labels = new Map<string, string>();
    const found = new Map<string, Item[]>();
    for (const row of rows) {
      labels.set(row.id, row.label);
      const list = found.get(row.id) ?? [];
      if (row.item !== null) list.push({ id: row.item, sku: row.sku });
      found.set(row.id, list);
    }
    ordersOf(merchant, [...labels].map(([id, label]) => ({ id, label })));
    for (const [order, list] of found) itemsOf(order, list);
  });
```

A built reply's columns are defined like the reference columns they were
selected from, matched by their original table and column names. Columns of a
table on the outer side of a `LEFT` or `RIGHT JOIN` are nullable, as MySQL sends
them. A reply split from a join defines a column of such a table as the join
sent it, which only knows that a primary key is `NOT NULL`, so select the column
from an inner table too where the join has one. `COUNT`, `SUM`, `AVG`, `MIN` and
`MAX` of such a column get the types MySQL gives them when it groups through a
temporary table. Without `GROUP BY`, or grouping by an index, MySQL sets some
column flags differently, but not their types or nullability. Name aggregates
with `AS` and format their values as MySQL does, such as `AVG` with four
decimals. Other columns are text. Each reference reply still answers one statement, so a claimed reply
is used up and each offered reply answers one candidate statement. The script
decides what the candidate receives, including the order of its rows, and
SPECTRE does not check it against the candidate's statement. A candidate
statement that finds no reply quarantines the candidate as `unmatched`, as does
a reply that nothing claims. A script fails when it throws, builds a row
without one of the statement's columns, or runs for longer than a second, not
counting time spent waiting in claims. A failure
while answering a candidate statement quarantines the candidate as `unable`. A
failure while splitting a reference reply offers nothing, so the candidate's
statements quarantine it as `unmatched`.

Saved replies wait for the candidate in memory. When they exceed
`--mysql-saved-replies-bytes`, the reference is still answered in full, and the
candidate is quarantined as `capacity`.

MySQL calls and quarantines are egress traffic with the protocol `mysql`. Their
route is the statement without its values, comments, optimiser hints or
spacing, in lower case with every name quoted, such as
``select `id` from `orders` where `merchant_id` = ?``. An `IN` list or the
rows an `INSERT` adds are written `(...)` when they hold only values, so their
length does not change the route. Other values keep a `?` each, as in
`select ?,?`, and so do strings that are not expressions, such as a password or
a file path. Numbers that describe the schema, such as `varchar(255)`, stay as
written. `count(1)` is routed as `count(*)`, since MySQL counts both
alike, and the JSON operators `->` and `->>` as the `json_extract` and
`json_unquote` calls they stand for. A statement that ends a transaction or names a savepoint is routed by
what it does: `COMMIT`, `ROLLBACK`, `SAVEPOINT`, `RELEASE SAVEPOINT` or
`ROLLBACK TO SAVEPOINT`. The command that selects a database without a
statement is `USE`, any other command that is not a statement is `command`, and
text that holds no statement the parser understands, such as a lone comment, is
`statement`. Routes
never include values.

### Events

Events cover background work: work that no request starts, such as a scheduled
job, a timer, a queued job or a consumed message. Add a paired `event`
[socket](#sockets) to serve them. The reference reports its events to its
`reference` address, and the candidate reports its events to and receives runs
from its `candidate` address. Both must be on a loopback address or a unix socket, and serve plain HTTP with JSON bodies
of at most 1 MiB.

An event is either side of a job. A service *triggers* an event when it enqueues
work, and *handles* one when it runs that work. Each side uses its own type
names, such as `SendInvoiceWorker` for the reference and `jobs/send-invoice` for
the candidate, and scripts map one onto the other.

| Endpoint | Listener | Purpose |
| --- | --- | --- |
| `POST /events` | both | Report an event that the service triggers or handles. |
| `GET /events` | candidate | Receive runs to handle, as Server-Sent Events. |
| `POST /events/{run_id}/result` | both | Report a run's result. |

`POST /events` takes `kind`, either `trigger` or `handle`, the event's `type`, a
JSON `payload`, and optional string `attributes`, which are logged but never
compared:

```json
{"kind": "handle", "type": "SendInvoiceWorker", "payload": {"invoice_id": 7}, "attributes": {"queue": "default"}}
```

Only the reference reports the events it handles. Before it runs a job, it
reports the job as a `handle` event:

- When the run is shadowed, SPECTRE answers `200` with `{"run_id": "..."}`, and
  sends the candidate the same job in its own terms. The reference runs the job
  as usual, then posts the job's result to `/events/{run_id}/result`.
- Otherwise SPECTRE also answers `200` with a `run_id`, which the candidate never
  receives. The reference runs the job and posts its result in the same way,
  and nothing about the job is compared. Its calls carry the run ID, so egress
  forwards them unpaired.

The candidate keeps a `GET /events` stream open. Each run arrives as an event
named `run`, whose data is `{"run_id", "type", "payload", "attributes"}`. The
candidate runs the job and posts its result to `/events/{run_id}/result`.
Results are JSON of any shape, and answer `204`. A run is shadowed only while a
stream is open and fewer than `--event-run-queue` runs are waiting. Runs still
queued when the last stream closes are dropped. The candidate reporting an event
it handles gets a `409`, and quarantines it as `unmatched`.

A run ID is the run's request ID, as an ID that ingress gives a mirrored request
is. Both services must pass it on to every dependency call their work for the
run makes: as the `spectre_request_id` member of the `baggage` header, and in a
comment on each MySQL statement. Egress then pairs those calls within the run.

Both sides report each event they trigger, with the request or run's `baggage`,
as a `trigger` event. SPECTRE answers `204` at once. Triggers pair within a
request as egress calls do. The candidate should report its trigger instead of
enqueuing the job, because the reference's copy of the job is the one that runs.
A reference trigger outside a mirrored request or shadowed run is not compared.
A candidate trigger outside one gets a `409`, and quarantines the candidate as
`pairing`.

Scripts declare event types by direction, with the same rules as other
protocols (see [Script rules](docs/script-rules.md)). `ingress.event(type)`
starts a rule for a reference type whose runs are shadowed, and
`egress.event(type)` one whose triggers pair. Both take the reference's type.
A rule can narrow what it selects first, then ends with one action. Rules
apply in declaration order, and a type can have several.

- `.pairs(candidateType)` names the candidate's type, which defaults to the same
  name. The first rule of a type that names one decides, for both directions.
- `.payload<From, To>(translate)` (ingress only) is what the candidate receives
  of a run: the reference's payload, of type `From`, translated into type `To`.
  Without it, the payload is delivered unchanged. The first rule of a type that
  has one decides. It delivers work and does not compare anything.
- `.optional()` (egress only) lets the candidate leave out a trigger of the
  type: an unclaimed reference trigger expires without quarantine. It belongs
  on a deciding rule, never a map rule.

The actions apply to a trigger's payload on egress, and to a run's result on
ingress. Only types with an ingress rule are shadowed, and a rule needs an
action to declare anything.

`.map<R, C>(mapping)` maps each side's payload, checked as `R` for the
reference and as `C` for the candidate, to a `C`, and the later rules apply to
the result. `.match<T>(normalise?)` pairs and compares by the payload as `T`, or
by what `normalise` returns for it. `.compare<T>(check)` pairs triggers by their
type alone, or compares a run's results, and a `check(reference, candidate)` that
returns `false` quarantines the candidate as `divergent`. `.ignore()` never
pairs the reference's triggers and quarantines a candidate trigger of the type as
`unmatched`; a run's results are not compared.

Traffic that no rule decides behaves as `match()` on JSON of any shape, so a
run is delivered unchanged and its results compare unchanged.

```ts
import { egress, ingress } from "spectre";
// Schema types: the reference names a job's arguments after its method's parameters.
import type { InvoiceArgs, InvoiceJob, Sent, Delivered, RateTick } from "jobs";

const toJob = (args: InvoiceArgs): InvoiceJob => ({ invoiceId: args.invoice_id });

// The reference's queued job, which the candidate runs as its own job type.
ingress
  .event("SendInvoiceWorker")
  .pairs("jobs/send-invoice")
  .payload<InvoiceArgs, InvoiceJob>(toJob)
  .map<Sent, Delivered>((sent, side) => (side === "reference" ? { delivered: sent.ok } : sent));
ingress.event("SendInvoiceWorker").match<Delivered>();
// Enqueuing the same job.
egress
  .event("SendInvoiceWorker")
  .pairs("jobs/send-invoice")
  .map<InvoiceArgs, InvoiceJob>((args, side) => (side === "reference" ? toJob(args) : args));
egress.event("SendInvoiceWorker").match<InvoiceJob>();
// A scheduled task that both sides name alike, whose results are not compared.
ingress.event("cron/refresh-rates").ignore();
// A job that the candidate may not enqueue.
egress.event("RecordAudit").optional().match<InvoiceJob>();
// A job whose payloads need only agree on the invoice.
egress.event("Receipt").compare<InvoiceJob>((reference, candidate) => reference.invoiceId === candidate.invoiceId);
```

Event quarantines have the protocol `event`, and their route is the event type.
A run result that differs quarantines the candidate as `divergent`. A trigger
that differs does too, and a missing one quarantines it as `unmatched`.
`--event-run-timeout` bounds how long a run waits for both results. A candidate
that has not posted its result by then is quarantined as `unable`. A run whose
reference posts no result is dropped, because the reference may have stopped.

### Redis

Add a paired `redis` [socket](#sockets) for each Redis server the services use,
such as a primary and a replica. The reference connects to its `reference`
address and the candidate to its `candidate` address, without TLS, so both
must be on a loopback address or a unix socket. The proxy relays each reference
connection to the server at the socket's `target`:

- `rediss://host[:port]` connects with TLS, and verifies the server's
  certificate for its host name, against the authorities in
  `--redis-upstream-ca=FILE` if given, or else the system's.
- `redis://host[:port]`, `host:port` or a unix socket connects in plaintext.

The port defaults to 6379. A target URL holds no credentials or database: the
reference's own `AUTH`, `HELLO` and `SELECT` reach the server, so the reference
connects with its own credentials. Point each service at its listener with a
plain `redis://` URL, keeping its credentials and database, even when it
reached the server with `rediss://`.

The proxy answers the candidate's `AUTH` itself and accepts any credentials, so
the candidate needs no secret.

Services tag each command of a mirrored request with its request ID by
wrapping it in `SPECTRE.EXEC`:

```text
SPECTRE.EXEC srid_01jx0000000000000000000000 GET fee_plan:7
```

The proxy removes the envelope before a reference command reaches the server.
A reference command without one goes to the server unpaired, and one with a
malformed ID quarantines the candidate as `pairing`. A candidate command of a
request needs the envelope as well.

Candidate commands never reach the server. Each is answered with the reply
that the reference got for the same command, on the same socket, in the same
database and request. Commands are the same when they read alike after the proxy reads them
into a `spectre.redis` payload:

- `SET`, `SETEX`, `PSETEX` and `SETNX` read as one `Set`, with any expiry in
  milliseconds as `expire.afterMs`, or as `expire.atMs` for `EXAT` and `PXAT`.
- `HSET` and `HMSET` read as one `HSet`, with its fields as a map.
- `DEL` reads as one `Del`, with its keys sorted.
- `EXPIRE`, `PEXPIRE`, `EXPIREAT` and `PEXPIREAT` read as one `Expire`.
- Any other command reads as a `Generic`, with its upper-case name and its
  arguments as written.

Arguments that are not UTF-8 are written as a NUL followed by their base64.
When the two services spell a command differently, the proxy translates the
reference's reply into the candidate's spelling, such as `1` from `SETNX` into
`OK` for `SET ... NX`. A reply that cannot be translated, such as `OK` from
`HMSET` for a candidate `HSET`, which replies with a count, quarantines the
candidate as `unable`.

RESP2 and RESP3 are negotiated per connection with `HELLO`; they are not Redis
server versions. By default, a paired command requires the reference and
candidate connections to use the same RESP version. A mismatch quarantines the
candidate as `unable`, even if that particular reply has the same wire form.
When the services intentionally use different protocols, permit conversion on
the deciding rule in the normalisation script:

```ts
egress.redis("HGETALL").convertRESP({ reference: 3, candidate: 2 }).match();
```

`reference` and `candidate` specify the negotiated RESP versions. The policy
permits only that direction; same-version replay always works without conversion.
The modifier also works with `compare`, `replaces` and `replacedBy`, and can be
combined with `optional`. It cannot be used on `map` or `ignore`; put it on the
later rule that decides replay instead. Scored sorted-set replies and stream
reads keep the structure their command uses in each protocol. Conversion still
quarantines replies whose structures cannot safely be translated: Lua, function,
module, `XINFO` and `ZMPOP` replies require the same RESP version.

A `MULTI` block pairs as one unit, under the route `MULTI`. The candidate's
commands in the block are answered `QUEUED`, and its `EXEC` gets the
reference's `EXEC` reply. Every command in a block names the same request.
`WATCH` and `UNWATCH` are not paired and need no request ID. The proxy answers
the candidate's itself, and the candidate's `EXEC` gets the reference's, so it
aborts when the reference's did.
Connection commands such as `PING`, `ECHO`, `SELECT` and `UNWATCH` queue inside
the block too. Successful queued connection changes take effect after `EXEC`;
`DISCARD` and an aborted `EXEC` leave the connection unchanged. `HELLO` inside
`MULTI` quarantines the candidate as `unable`.

The proxy answers the candidate's connection commands itself, such as `HELLO`,
`AUTH`, `SELECT`, `PING`, `ECHO` and `CLIENT SETNAME`, and follows the
reference's `SELECT`, `HELLO` and `RESET`. Commands whose replies are not one
for each command, such as `SUBSCRIBE` and `MONITOR`, and commands that block,
such as `BLPOP` or `XREAD BLOCK`, quarantine the candidate as `unable`. After a
reference sends one, the proxy relays the rest of its connection unpaired.

Reference replies wait for the candidate within `--redis-saved-replies-bytes`
(32MiB by default). A reply that does not fit quarantines the candidate.

Redis quarantines have the protocol `redis`. Their route is the command's name,
so keys never appear in routes, or the pattern of the first script rule that
matches the command:

```ts
import { egress, field } from "spectre";
import type { Set } from "spectre.redis";

egress.redis("GET fee_plan:{merchant}").match();
egress.redis("LPUSH request_log:**").optional().match();

// The two services set slightly different expiries.
field<Set, "expire">((expire) => expire && { afterMs: 3600000 });
```

A pattern is a command name, optionally followed by a pattern for the command's
first key, where `*` and `{name}` match within a `:`-separated segment and `**`
across segments. A command that names no key, such as `SCAN`, matches only a
pattern without one.
`.optional()` lets the candidate leave out the reference's matching commands.
The `field` and `message` normalisers apply to the `spectre.redis` payload
types as they do to any other.

Rules apply in the order scripts declare them, and the first rule that selects
a command decides how it pairs, except for `map` rules, which pass on what they
return:

- `.match()` pairs commands by their payload. `.match(normalise)` pairs them by
  what `normalise` returns for each side's payload, while the candidate still
  gets the reference's reply.
- `.map((command, side) => command)` maps each side's commands, then applies
  the later rules to the result, such as to pair keys that the two services
  name differently. Replies are not mapped.
- `.compare({ expireMs })` pairs commands by name and first key, then lets
  their expiries differ by up to `expireMs` milliseconds and requires the rest
  to be equal. Both expiries must be relative, or both absolute.
  `.compare((reference, candidate) => boolean)` decides with a function
  instead. A candidate command that fails the check quarantines the candidate
  as `divergent`.
- `.ignore()` never pairs the reference's commands, such as ones that only the
  reference sends, whether or not they belong to a request. A candidate command that the rule selects quarantines the
  candidate as `unmatched`, as nothing answers it.

The functions see commands as their `spectre.redis` payloads. A compare rule
pairs a command by a `Compared` payload, which holds only its name and first
key, and `map`, `normalise` and `compare` also apply to the commands of a
`MULTI` block. Every command in a block must permit an actual protocol
conversion, including when `EXEC` fails or aborts. Empty blocks require the same
RESP version on both connections.
Optional, ignore and replacement rules inside a `MULTI` block quarantine the
candidate as `unable`: they cannot change the atomic block's command positions.

Replacements answer the candidate's commands from reference commands of other
patterns, when the two services read the same data with different commands.
One candidate command can combine the replies of several reference commands,
and one reference command's reply can split into replies to several candidate
commands:

```ts
// The candidate reads with one MGET what the reference read with a GET per key.
egress.redis("MGET").replaces("GET fee_plan:*").using((command, [get]) =>
  command.kind === "generic" ? command.arguments.map((key) => get(key)) : null);

// The candidate reads with a GET per key what the reference read with one MGET.
egress.redis("MGET").replacedBy("GET fee_plan:*").using((command, reply, [get]) => {
  if (command.kind === "generic" && Array.isArray(reply)) {
    command.arguments.forEach((key, index) => get(key, reply[index]));
  }
});
```

A combining `using` function gets the candidate's command and one claim per
source pattern. A claim takes the source command's arguments after its name,
waits for the reference's reply to that command in the same request, and
returns it. A reply that a claim takes answers nothing else. The function
returns the candidate's reply. A splitting `using` function, declared with
`replacedBy` on the reference's command, gets that command, its reply, and one
offer per target pattern. An offer
takes a candidate command's arguments after its name, then the reply that
command gets. Replies are as RESP2 has them: a bulk string is a string, an
integer a number, a null `null`, an array an array, and status and error
replies `{ status }` and `{ error }`. A claim or offer whose arguments do not
match their pattern, or a function that throws, quarantines the candidate as
`unable`.

Replacement callbacks use the RESP2 representation regardless of the negotiated
connection versions. That internal representation does not authorize replay
between different connection protocols. Put `convertRESP` before `replaces` to
permit conversion for each claimed source, or before `replacedBy` to permit it
for the offered parts. An explicit policy on a source or target's deciding rule
also applies; the candidate's policy takes precedence when both are present.

### StatsD metrics

Both services usually push StatsD metrics to the same metrics agent, so the
candidate's metrics would be reported as the service's. Point each service at
its own address of a paired `statsd` [socket](#sockets) instead, and the proxy
forwards the reference's metrics to the agent at its `target` unchanged and
discards the candidate's:

```toml
[socket.metrics]
policy = "pair"
protocol = "statsd"
reference = "unix:@spectre-statsd-reference.sock"
candidate = "unix:@spectre-statsd-candidate.sock"
target = "unix:@veneur.sock"
```

These addresses are datagram sockets: `host:port` is UDP, and `unix:` is a unix
datagram socket. The socket needs a `target` exactly when it has a `reference`,
so a socket with only a `candidate` discards the candidate's metrics. Without
the socket, the proxy relays no metrics.

Forwarding never holds up the reference. A datagram the agent does not take
within 100ms, such as while it is starting or has stopped reading, is dropped,
as StatsD clients drop it. The proxy logs when forwarding starts, stops and
recovers, and the first time it discards a candidate datagram.

#### Comparing metrics

When scripts declare StatsD rules and the StatsD socket has a `reference`, the proxy
also compares the two sides' metrics. Each rule selects metrics by name, where
`*` matches within a dot-separated segment and `**` across segments, and
optionally by tag. Rules apply in declaration order:

- `map(fn)` maps each side's metric to the series it is compared as, then
  passes it on to the later rules. `fn` receives the metric's `name`, `type`
  and `tags`, never its values, and the `side` it came from. It returns a
  `name`, optional `tags` that replace the metric's own, and an optional
  `scale` for its values. It always returns a metric: `ignore()` drops series.
- `match(normalise?)` expects both sides to send the series, and every
  statistic to be equal. With `normalise`, which receives the metric and
  returns a `name` and optional `tags`, it pairs the series by what `normalise`
  returns.
- `compare(comparison)` expects both sides to send the series, and checks the
  statistics the comparison names in each window. Instead of a comparison,
  `compare(check)` takes a function of the reference's and the candidate's
  statistics in the window, such as `{ count: 12, p95: 40, ... }` with the
  statistics the series' type has, and returns whether they are acceptable. A
  function that returns `false` quarantines the candidate as `divergent`.
- `ignore()` drops the series from both sides.
- `optional()` before `match` or `compare` lets the candidate leave out the
  series, which then passes in the windows where it sends none. The candidate
  may not send a series that the reference does not.

`tag(name, value)` narrows a rule to metrics whose tag equals `value` or that a
function of the tag accepts, before or after `optional()`. A series that no
rule decides is matched as `match()` does.

```ts
import { egress } from "spectre";

egress.statsd("jvm.**").ignore();
egress.statsd("feeplans-fe.cache_*").ignore();
egress.statsd("framework.actions.service_api.response_codes")
  .tag("code", (code) => code !== undefined && code.endsWith("s"))
  .ignore();
egress.statsd("framework.actions.service_api.response_codes").map((m) => ({
  name: "framework.http.response_codes",
  tags: { endpoint: m.tags.api, code: m.tags.code },
}));
egress.statsd("framework.http.cache_hits").optional().compare((reference, candidate) =>
  candidate.total! >= 0.9 * reference.total!);
egress.statsd("framework.http.response_codes").compare({ total: { upper: 0.05, lower: 0.05 } });
egress.statsd("framework.http.response_times").compare({
  count: { upper: 0.05, lower: 0.05 },
  p95: { upper: 0.5, lower: 1, slack: 1 },
});
egress.statsd("**").ignore();
```

The proxy totals each series per side over `--statsd-window` (1m by default),
and judges a window `--statsd-settle` (10s) after it ends, so that late metrics
still count. Sample rates are taken into account. A comparison names the
statistics it checks:

| Statistic | Metric types | Value |
| --- | --- | --- |
| `total` | counter | The sum of the counts. |
| `mean` | gauge | The mean of the values. |
| `members` | set | How many distinct members were sent. |
| `count` | timer, histogram, distribution | How many values were sent. |
| `p50`, `p75`, `p90`, `p95`, `p99` | timer, histogram, distribution | The percentile of the values, within 1%. |

`total` and `count` are compared on running totals since comparison started,
not per window. Both sides get the same requests, so their totals converge,
and a metric that lands in the next window shifts them only briefly. Running
totals are compared once either side's reaches `--statsd-min-total` (50). The
other statistics are compared per window.

A series is checked only on the statistics its type has, so one rule can
compare counters and distributions. A rule whose statistics a series' type has
none of quarantines it as `unable`. `match` checks every statistic of the
series' type with a tolerance of 0.

Each statistic takes a tolerance in fractions of the reference's value, where
`0.1` is 10%. `upper` fails a candidate more than that fraction above the
reference, and `lower` one more than that fraction below it. A bound left out
is 0, so `{}` requires equal values, and `lower: 1` lets a non-negative value
fall to 0. `slack` widens both bounds by an amount in the statistic's own units.
Use it where values are small or whole numbers, such as a timer that records
whole milliseconds: `p95: { upper: 0.2, lower: 0.2, slack: 1 }` lets a 1ms
reference p95 meet a 0ms or 2ms one.

A series that only one side has sent counts as 0 on the other side, so its
`total` or `count` check, or a set's `members` check in the window, decides
whether that fails. `lower: 1`, or a slack of at least the reference's value,
lets the candidate leave it out, and a slack of at least the candidate's value
lets it send a series the reference does not. Without such a check, and always
for gauges, a series that one side leaves out of a window fails.

A series that fails in `--statsd-failing-windows` (3) of its windows in a row
quarantines the candidate. A window in which it matches ends the run, and a
window without it does not. A rule that cannot judge a series quarantines the
candidate at once. The reasons are:

- `unmatched` when the reference sends a compared series that the candidate
  leaves out, or the other way round, beyond the tolerance.
- `divergent` when both send it and a statistic differs beyond its tolerance.
- `unable` when none of a rule's statistics fit a series' type, a compare
  function throws, or a mapped scale makes a value too large to take
  percentiles of. End the scripts with `egress.statsd("**").ignore()` to ignore
  every series that no other rule decides, which the proxy otherwise matches.
- `capacity` when a window holds more than `--statsd-max-series` series.

Comparison starts with the window in which the candidate first sends a
compared series, or once `--statsd-candidate-startup-timeout` (5m) passes.
Windows in which the proxy could not keep up and dropped datagrams are skipped
and restart the running totals and runs, and comparison stops once the candidate is quarantined in either direction.
Quarantine reasons never quote values. They name the series by its name and
tag names, such as `http.latency{endpoint}`, and say which bound each statistic
exceeded, for example `distribution http.latency{endpoint}: running count
below the 10% lower bound, p95 above the 20% upper bound, in 3 successive 1m0s
windows from 10:02:00`. A divergence also lists each statistic that differs,
such as `~ count` and `~ p95`.

### Quarantine

A mirror quarantines its candidate for one of these reasons:

| Kind | Reason |
| --- | --- |
| `divergent` | The candidate's response differed from the reference's, or a dependency call's request differed from the only reference call it could pair with. |
| `unmatched` | The candidate or reference made a dependency call the other did not. |
| `unlisted` | A request's route is in no node of the [migration state](#migration-state). |
| `pairing` | The mirror could not pair the candidate's traffic with the reference's. |
| `unable` | The mirror could not compare or replay the traffic. |
| `capacity` | Candidate work exceeded a concurrency or buffer limit. |

A mirrored request that does not finish within `--candidate-timeout` quarantines
the candidate as `unable`. The reason says whether the candidate or the reference
was too slow, or whether the comparison did not finish.

A quarantined candidate gets no more traffic until the mirror restarts. A
quarantine in either direction stops ingress and egress alike, and cancels the
candidate's work in flight. Only the first quarantine is reported, so a response
that the stopped candidate fails to answer never adds a second. Once the mirror
starts shutting down, nothing quarantines the candidate, not even responses that
differ or calls left unmatched. The reference and its clients are unaffected.

A cancelled reference request never quarantines the candidate. When a client
cancels a request, or the reference's response is aborted, ingress stops the
candidate's copy and compares neither response. A candidate dependency call that
pairs with a reference call the reference gave up on gets a `502` without
quarantine.

A divergence report lists the paths where the responses differ and how. It
never includes values, because production payloads can hold personal data:

| Mark | Meaning |
| --- | --- |
| `-` | The reference has a value at the path and the candidate does not. |
| `+` | The candidate has a value at the path and the reference does not. |
| `~` | Both have values of the same JSON type that differ. |
| `!` | Both have values of different JSON types, which the report names. |

A different status is reported at `$status` with both statuses, such as
`200 → 500`. Differences at several list indexes or map entries merge into one
entry with `[*]` and a count, such as `- $.fees[*] ×2`. A report holds at most
100 differences and says when it reached that cap.

## Comparison scripts

### Schemas

`--schema-dir` is required. Every `.ts` file in it, including subdirectories,
contains only `declare module "name" { ... }` blocks. A type's name is its module
name followed by its namespace path, such as `weather.GetForecastV2Response`, so
separate services cannot collide. Modules share nothing unless one imports another.
Use interfaces or object aliases, namespaces, optional members, scalar types, arrays,
`Record<string, T>`, string-literal unions, unions of object types, and `unknown` for
JSON of any shape. Unsupported constructs fail at startup. Raw JSON must match the declared shape;
unknown keys, missing required members, and nulls are rejected.

A value holds null only if its type is `T | null` or `null | T`, where `T` is any
supported type. This applies to members, array elements, and `Record` values, such
as `(string | null)[]`; `note?: T | null` also lets a member be absent. A bare `null`
or any other union is unsupported, as are nullable values in protobuf messages. A
null is its own JSON type in difference reports and reaches field normalisers as
`null`; message normalisers and normalisers of fields beneath a null object skip it:

```ts
declare module "processing_fees" {
  export interface Fee {
    fee_plan_id: string | null;
    note?: string | null;
  }
}
```

A `bigint` member holds a JSON number that is an integer of any size. SPECTRE keeps
it exact, and scripts receive it as a JavaScript `BigInt`. A script may return a
`BigInt` wherever JSON allows a number. A `bigint` must be written as plain
digits, without a decimal point or an exponent.

A union of object types names each member by its interface or alias. The members
must share a required member of string literals that no two members share, such as
`kind` below. SPECTRE uses it to choose the member that checks a value. When the
reference and candidate hold different members, their fields are reported as
differences. Message normalisers of a member apply wherever a union holds that member:

```ts
declare module "payments" {
  export type Source = Card | Account;
  export interface Card { kind: "card"; last4: string }
  export interface Account { kind: "account"; balance: bigint }
}
```

Every schema also includes SPECTRE's built-in modules. `spectre.connect` declares
`Error`, the body of a failed Connect response, and `spectre.mysql` declares
`Pairing`, what egress pairs a MySQL statement by. `spectre.http` declares
`Digest`, a body compared as `Bytes`, and `TextRequest` and `BytesRequest`, the
egress calls that match as `Text` or `Bytes`. A Connect error body that is not a
valid `Error` fails to decode. Schemas cannot declare the `spectre`,
`spectre.connect`, `spectre.mysql`, or `spectre.http` modules.

Protobuf traffic also needs binary `FileDescriptorSet` files, each including its
imports, in `--descriptors-dir`. Every `.pb` file in it, including
subdirectories, is loaded.

### Generating schemas

For protobuf traffic, generate declarations with
`spectre gen proto --descriptors-dir=DIR --output=DIR`, which writes one `.d.ts`
file per protobuf file.
Wire descriptors must agree with those declarations. ProtoJSON defaults are emitted
so required scalar, array, and map members are present. Oneofs become optional sibling
members. Arbitrary JSON well-known types, including `google.protobuf.Any`, are unsupported.

Payload validation rejects any property that a declaration does not list.

For editor support, write the `spectre` module declaration, and the built-in modules above,
with `spectre gen module --output=spectre.d.ts`. The complete built-in scripting
API is available in the checked-in [TypeScript declaration](docs/spectre.d.ts).

### Scripts

`--scripts-dir` loads every `.ts` script, including subdirectories. Scripts can
import relative modules inside the directory, the virtual `spectre` module, and
types from schema modules. At startup the host type-checks the scripts against the
schema with the TypeScript 7 checker, and any error stops it.

```ts
import { field, ingress } from "spectre";
import type { GetForecastV2Response } from "weather";

ingress.http("GET /v2/forecast").match<GetForecastV2Response>();
field<GetForecastV2Response, "alerts">((alerts) =>
  alerts?.sort((a, b) => (a.id ?? "").localeCompare(b.id ?? "")),
);
```

The `spectre` module provides:

| Function | Purpose |
| --- | --- |
| `ingress.http(select)` | Start a rule that maps, matches, compares, or ignores responses. |
| `egress.http(pattern)` | Start a rule that pairs dependency calls, as `<METHOD> <host>/<path>`. |
| `ingress.event(type)` | Start a rule for a background job type whose runs are shadowed, as [Events](#events) describes. |
| `egress.event(type)` | Start a rule for a background job type whose triggers pair. |
| `field<T, "path">(normalise)` | Normalise one field of every `T`. |
| `message<T, N>(normalise?)` | Declare `N` as the normalised type of `T`, and normalise every `T`. |
| `variable(name)` | Read a script variable. |

Type arguments are required, and they must name object types declared by name in
a schema module or at the top level of a script. A script's type is named by its
own name, so two scripts may not declare types of the same name. The host reads
type arguments from the checker, so aliases and namespace imports work.

### Normalisers

`field<T, "path">(callback)` uses JSON field names. Paths descend through objects
with dots and through lists with `[]`, such as `users[].name`.
`message<T>(callback)` applies wherever that object type occurs. Missing optional
values arrive as `undefined`, and returning `undefined` removes a value. A
normaliser must return its normalised type, and any other result, including one
without a required field, fails the comparison.

Each type's values are compared as its normalised type, which is the type itself
unless a script declares one. To remove a required field, declare a normalised
type that makes it optional, and name that type in field normalisers:

```ts
import { field, message } from "spectre";
// Account is { id: string; balance: string; updatedAt: string }.
import type { Account } from "billing";

interface NormalisedAccount {
  id: string;
  balance: string;
  updatedAt?: string;
}

message<Account, NormalisedAccount>();
field<NormalisedAccount, "updatedAt">(() => undefined);
```

A normalised type must have the same fields and types as the type it normalises,
except that it may make required fields optional. Where a field holds another
object type, it must hold that type's normalised type. A type without a declared
normalised type has its fields' types normalised for it. The callback is optional,
and each type has at most one normalised type.

### Ingress rules

`ingress.http(select)` starts a rule for requests matching a ServeMux pattern, such
as `GET /v2/forecast` or `/` for every request, or that a function accepts. The
function receives the method, path, and headers by lower-case name.
`.requestHeader(name, ...)` narrows it to requests whose header, with its values
joined by `, `, equals a string, or that a function accepts; the function receives
`undefined` for a missing header. `.status(...)` narrows it to responses with the
given codes, or whose status a function accepts, and `.responseHeader(name, ...)`
to responses by a header as `.requestHeader` does. A rule may name several
headers, and must match all of them. Rules apply in declaration order. A `map` rule
passes what it returns on to the later rules, and the first other rule that
selects a response decides how it is compared. Both sides share the request, but
each selects rules by its own status and headers, and responses no rule decides
are compared as `match()` does, decoded by their content type. A rule with only a pattern and
request header values that ignores a request skips it before either response
arrives.

`.match<T>(normalise?)` decodes the body as `T` and compares the responses after the
normaliser, which returns a new `{ status, body }`; members it leaves out are not
compared. `T` may be `Text` to compare the body as exact text, `Bytes` to
compare it by its size and SHA-256 digest, `unknown` to compare JSON of any
shape, or a named union of object types. Protobuf responses cannot be decoded as
`unknown` or a union. A `Bytes` body is hashed as it streams after removing a
`gzip` or `aws-chunked` `Content-Encoding`, so `--comparison-max-body-bytes`
does not limit it. Its normaliser receives the body as
`{ size, sha256 }`, and differences are reported as `$.size` and `$.sha256`.

`.map<R, C>(mapping)` decodes the reference's response as `R` and the candidate's as
`C`, and calls `mapping({ status, body }, side)` on each, where `side` is
`"reference"` or `"candidate"`. It returns a `{ status, body }` of `C`, which the
later rules see. When `R` and `C` are the same type, the function may take
only the response. Later status selectors read the mapped status; if a map
removes the status, no later status selector selects it. `.compare<T>(check)`
decodes both responses as `T`, and `check(reference, candidate)` returns whether
the candidate's is equivalent;
`false` quarantines the candidate as divergent, and no other part of the responses
is compared. `.ignore()` skips comparison, so the responses never quarantine the
candidate:

```ts
import { ingress, type Text } from "spectre";

ingress.http("GET /_status").ignore();
// Compare only the status of server errors, whose bodies differ between stacks.
ingress.http("/").status((status) => status >= 500).match<Text>(({ status }) => ({ status }));
// Compare the count and not the order of a list.
ingress.http("GET /v1/users").compare<ListUsersResponse>((reference, candidate) =>
  reference.body?.users?.length === candidate.body?.users?.length);
ingress.http("GET /v2/forecast").match<GetForecastV2Response>();
```

### Script variables

Values that differ between environments, such as dependency hosts, come from
script variables. Pass each with `--script-variable=NAME=VALUE`, and read it with
`variable(NAME)` from the `spectre` module. A script that reads an unset variable
fails to load:

```ts
import { egress, variable } from "spectre";
import type { FetchForecastRequest } from "forecasts";

egress.http(`GET forecasts.${variable("environment")}.example/v1/forecasts/{location}`).match<FetchForecastRequest>();
```

## Migration state

A migration state file records a service's modules as nodes, what each depends
on, and whether each is migrated yet. With `--state-file`, ingress compares only
what the candidate already implements:

- A request on a route of a `migrated` node is mirrored and compared.
- A request on a route of a `pending` node goes to the reference only.
- A request on a route that no node lists goes to the reference only, and
  quarantines the candidate as `unlisted`. Routes that scripts ignore and gRPC
  reflection need no node.

Without a state file, ingress mirrors every request.

Each node is a table under `nodes`, keyed by a kebab-case ID:

```toml
[nodes.money]
status = "migrated"

[nodes.ledger-client]
depends_on = ["money"]
status = "migrated"

[nodes.ledger-client.egress.http]

[nodes.invoices-api]
depends_on = ["money", "ledger-client"]
status = "migrated"

[nodes.invoices-api.ingress.http.routes]
"GET /v1/invoices/{id}" = {}
"POST /example.invoices.v1.InvoiceService/CreateInvoice" = {}

[nodes.reports-api]
depends_on = ["money"]
status = "pending"

[nodes.reports-api.ingress.http.routes]
"GET /v1/reports/{id}" = {}
```

| Field | Meaning |
| --- | --- |
| `depends_on` | IDs of nodes whose code this node calls or imports. |
| `status` | `pending`, only in the reference, or `migrated`, in the candidate as well. Defaults to `pending`. |
| `<direction>.<protocol>` | A kind of IO the node's own code performs, holding that kind's settings. |

The kinds of IO are `ingress[http]`, which lists the routes it handles under
`routes`, `ingress[event]`, which lists the reference event types it handles
under `types`, and `egress[http]`, `egress[mysql]`, `egress[event]` and
`egress[statsd]`, which take no settings. Write a node that sends MySQL statements as
`[nodes.<id>.egress.mysql]`. A handled event whose type no node lists quarantines
the candidate as `unlisted`, and one in a pending node is not shadowed.

A node with no IO is a library, shared by more than one other node. Each route
belongs to one node, so a divergence on a route also names the node to fix.
Ship the state file with the candidate from the same commit, so the mirrored
routes always match what the candidate implements.

`spectre state types` describes each node type and its settings, for a person or
agent writing the file. `--json` prints JSON.

`spectre state validate` checks the file, `spectre/state.toml` by default or
`--state-file`. It fails on errors and warns about nodes that no ingress node
reaches, which are dead code or run from something SPECTRE does not mirror.
Unknown keys, or a value of the wrong type, stop the check, so it reports only
those first. An invalid state also stops `spectre proxy` at startup.

`spectre next` lists the nodes to migrate next, dependencies first, so that
ingress traffic can verify them as soon as they are migrated. Each step holds one
pending ingress node and the pending nodes it depends on. It picks the step with
the fewest nodes that have IO, then the fewest nodes, then the lowest ingress
node ID. `--json` prints each node as JSON, with the settings of each kind of
IO it has. It prints that every node is migrated when none is pending, and
fails when no ingress node reaches the pending nodes left.

`spectre done <node>...` marks nodes migrated after they are added to the
candidate. It rewrites the file in a canonical layout, with keys sorted and
comments dropped, so after the first rewrite each change is only status lines.
It writes nothing when a node is unknown or the state would be invalid, for
example because a node depends on one still pending, and nothing when every
node is already migrated. It does not commit.

### Agent skills

The `spectre` binary carries agent skills that guide an LLM through a
migration: `spectre-plan` writes the migration state, `spectre-migrate`
migrates the next step, and `spectre-schema` writes the comparison scripts.
`spectre skills install` writes each skill to a directory of its own in
`~/.agents/skills`, or in the directory `--dir` names, such as
`~/.claude/skills`. It replaces an installed skill of the same name, so running
it again updates the skills to this binary's version, and leaves other skills
alone.

## SPECTRE server

`spectre serve` collects the states that mirrors stream to it: each mirror's
candidate revision, SPECTRE version, uptime, and quarantine, if any. The server also records each quarantine as a
divergence that outlives the mirror run. It listens on `127.0.0.1:50070` by
default and keeps everything in memory, so a restart loses it. To keep them in Redis instead, pass a Redis URL to `--storage`, such as
`--storage=redis://localhost:6379/0`. For a Redis Cluster, use the
`redis-cluster` scheme, or `rediss-cluster` for TLS, and list further seed
nodes with `addr`, such as
`--storage=redis-cluster://localhost:7000?addr=localhost:7001`.

Every mirror reports to a server, so `spectre proxy` requires its URL,
`--server-url`, and the mirror's identity, `--service`, `--environment`, and
`--revision`, the candidate's commit. Set them in a deployment with the
matching `SPECTRE_SERVER_URL`, `SPECTRE_SERVICE`, `SPECTRE_ENVIRONMENT`, and
`SPECTRE_REVISION` variables.

Where the server is only reachable through a service mesh's unix egress socket,
pass the socket as `--server-socket` and the server's mesh address as
`--server-url`. Every call dials the socket, and the mesh routes it by the URL's
host, such as `--server-url=http://spectre.mesh --server-socket=@egress.sock`.

A mirror sends everything to the server over one stream, which begins with its
whole state. It then sends each quarantine as it begins. Every
`--server-keepalive-interval` (30s by default) when nothing else is sent, it
sends the number of requests its ingress proxy has compared on each route, and
the number each side sent through each proxy while it mirrored, if those changed,
or else a keepalive. Each count covers at most 100 routes, and counts requests
to any further routes together. Keep the interval below the idle timeout of any proxy in front of the server;
Caddy, for one, ends a request stream after 60s without data. When the stream
fails, the mirror logs it and reconnects with backoff, from 1s up to 1m. It also
replaces the stream after `--server-stream-max-age` (10m by default, with
jitter), so streams spread across server replicas.

### Authorization

By default the server allows every request that reaches it, so access control
is left to the service mesh. To decide which callers may use the API, pass a
TypeScript policy module to `--authz-policy` (`SPECTRE_AUTHZ_POLICY`).

The module's default export must be a function that takes a `Request` and
returns a `boolean`, or a `Denial` from `deny`. The server calls it for every
API request, and lets the request through only when it returns `true`. The
server answers `403 Forbidden`, and logs a warning, when the policy:

- returns anything other than `true`
- throws
- runs for longer than `--authz-timeout` (100ms by default)

The warning gives the request's method and path. If the policy threw, it also
gives the error, and if it returned `deny(reason)`, it gives the reason. The
client only ever gets a plain `403 Forbidden`, so a reason can say why a
caller was turned away without telling the caller.

The liveness and readiness endpoints, `/livez` and `/readyz`, skip the policy,
so probes need no authorization.

The policy imports its types and helpers from the `spectre.authz` module:

```ts
declare module "spectre.authz" {
  export interface Request {
    /** HTTP method, such as "POST". */
    readonly method: string;
    /** URL path, such as "/spectre.v1.SpectreService/ClearDivergences". */
    readonly path: string;
    /** Headers keyed by lowercase name, each with its values in the order sent. */
    readonly headers: { readonly [name: string]: readonly string[] | undefined };
  }

  export interface Certificate {
    readonly by?: string;
    readonly hash?: string;
    readonly subject?: string;
    readonly uri?: string;
    readonly dns: readonly string[];
  }
  export function parseXFCC(header: string | readonly string[] | undefined): Certificate[];

  export interface SPIFFEID {
    readonly trustDomain: string;
    readonly path: string;
    readonly namespace?: string;
    readonly serviceAccount?: string;
  }
  export function parseSPIFFE(uri: string): SPIFFEID | undefined;

  /** Opaque: only `deny` creates one. */
  export interface Denial {}
  export function deny(reason: string): Denial;
}
```

Each API method has the path `/spectre.v1.SpectreService/<Method>`, such as
`ListDivergences`, `ClearDivergences`, or `Update`. The `Host` header is not
among the headers.

`parseXFCC` reads an `X-Forwarded-Client-Cert` header, in the format Envoy
documents, and returns one `Certificate` for each proxy that added an element,
oldest first. Pass it `request.headers["x-forwarded-client-cert"]`; a request
without the header gives an empty array. Each proxy appends the certificate of
the client it received the request from, so the last element is the server's
immediate peer, and only the elements that trusted proxies added can be
trusted. A field the proxy left out or left empty is absent. `Cert` and
`Chain` are not parsed. `parseXFCC` throws if the header is malformed, such as
when a quote is never closed, text follows a quoted value, or a key other than
`DNS` repeats in one element, so a forged element cannot change how the ones
after it are read. A policy that does not catch the error denies the request.

`parseSPIFFE` parses a URI, such as a certificate's `uri`, as a SPIFFE ID, and
returns `undefined` if it is not a valid one. An Istio ID, whose path is
`/ns/<namespace>/sa/<service account>`, also gives its `namespace` and
`serviceAccount`. Compare the trust domain as well as the namespace and
service account, because any workload can name a service account.

The server type-checks the policy, and runs its top-level code once, when it
starts. A policy that is missing, fails to type-check, has no suitable
default export, or throws while loading stops the server from starting. A
policy can import only the `spectre.authz` module. The server reuses each
loaded copy of the policy for many requests, so do not keep state between
calls.

This policy lets Istio callers from the `spectre` namespace use the whole API,
and every other caller only list divergences:

```ts
import { deny, parseSPIFFE, parseXFCC, type Request } from "spectre.authz";

export default function authorize(request: Request) {
  const certificates = parseXFCC(request.headers["x-forwarded-client-cert"]);
  const peer = certificates[certificates.length - 1]?.uri;
  const caller = peer === undefined ? undefined : parseSPIFFE(peer);
  if (caller?.trustDomain === "cluster.local" && caller.namespace === "spectre") {
    return true;
  }
  if (request.path === "/spectre.v1.SpectreService/ListDivergences") {
    return true;
  }
  return deny(`${peer ?? "an unknown caller"} may only list divergences`);
}
```

Trust a header only if the mesh sets it and removes any value the client sent.
Check how your mesh handles it. Envoy, for one, can be configured to append to
an incoming `X-Forwarded-Client-Cert` instead of replacing it, which is why the
example reads only the last element.

### Status

List the reporting mirrors and recorded divergences with
`spectre status --server-url=URL`. The URL defaults to `http://127.0.0.1:50070`,
where `spectre serve` listens by default. Repeat `--server-url` to list the mirrors of
several servers together, such as one per deployment; `status` fails if any of
them does, so no server's mirrors go missing. Filter with `--service`,
`--environment`, `--revision`, or `--node`, and print JSON with `--json`. Each
mirror lists the calls on each route whose responses it has compared, which lag
by up to the keepalive interval. Calls ingress does not mirror, or that arrive
after a quarantine, are not counted. A
mirror stays listed until it sends nothing for the server's `--state-ttl`
(90s by default), so keep that above the keepalive interval. A mirror stays
quarantined until it restarts.

```
feeplans-fe cc009bd staging-green-us-west-2 spectre v0.52.0, up 4h25m33s
  ingress http GET /v2/processing-fees: response differences (node processing-fees-v2)
    ! $.currency string → null
    ~ $.fees[0].rate_bps
    + $.fees[*].roundingMode ×4
    - $.fees[*].rounding_mode ×4
    - $.fees[*] ×2
  quarantined 2026-11-06T01:28:53Z
```

Redis stores each service environment as one atomic JSON record in
`spectre:v6:environments`. A storage format upgrade starts with empty state in a
new namespace on the same Redis database. Earlier records stay in their original
keys. Live state repopulates as mirrors report, and divergence history and call
totals start fresh.

Mirrors report a process ID; mirrors without IDs share one counting checkpoint.
Use one Redis namespace version for all servers that should share mirror state.

Each service environment lists compared calls by route across mirror runs, so
redeploys keep the total. A new quarantine or `status clear` restarts the count;
subsequent reports count only increases beyond each run's reset baseline. Calls
from a quarantined run are excluded. The header shows when and why counting
started and how many runs contributed. Each route includes the reporting run's
share. `status --json` includes the same totals in `callTotals`.

Totals outlive the live-state TTL and remain visible when no mirror is reporting.
`--calls-ttl` controls their retention after the last state or call-count report
(7 days by default); heartbeats only refresh live state. A run's checkpoints are
compacted after a day without a state or call-count report. If another report
has compacted it and that run returns, its cumulative calls count again.

The server keeps the latest divergence of each direction of a service
environment, through redeploys and stopped mirrors, until someone clears it with
`spectre status clear --service=SERVICE --environment=ENVIRONMENT`, which
clears it on every server `status` calls and restarts the call total. A
clear also ignores the quarantines that mirrors still running report, so a
cleared divergence only returns if the candidate quarantines again.

### Web frontend

The server also serves a web page at its address, such as
`http://127.0.0.1:50070/`. The page shows each mirror and its divergences from
that server's storage, and updates as mirrors report. It leaves out the call
totals that `spectre status` lists. It is read-only, so clear divergences with
`spectre status clear`.

For each reporting mirror, the page draws a diagram of the current run. It shows
traffic flowing from clients through the ingress proxy to the reference and the
candidate, and from both through the egress proxy to each egress target. A
target is a protocol, such as HTTP or MySQL, and for HTTP the host its routes
name. Only the reference's requests reach a target, because the proxy answers
the candidate's itself. Each path is labelled with its request count, and a dot
travels along it as the count grows. A quarantined proxy or target is marked.
Below the diagram, ingress and each egress target chart their requests by
route, with the reference's and the candidate's side by side, and mark the
route that quarantined them. A quarantine stops mirroring, so the candidate's
paths show as stopped and its counts stop growing. The reference's counts
include every request it gets, mirrored or not, so they keep growing. MySQL is
the exception: after a quarantine the proxy stops reading the reference's
statements, so it no longer counts them. A run counts at
most 100 routes for each protocol in each direction and adds the rest to
`other routes`.

With Redis storage, every server sharing the database and namespace shows every
mirror. Each server announces its writes on the Redis channel
`spectre:v6:changes`, and the page shows a change within about a second. A mirror
that stops reporting drops off within 5s of its `--state-ttl` running out.

The page reads the `WatchDivergences` call of the SPECTRE service protocol. It
streams what `ListDivergences` returns, first as it is and then each time it
changes. The stream can be quiet for long periods. A proxy in front of the server
may end it after an idle timeout, and the page then reconnects.

## Custom binaries

A team can build its own `spectre` binary that keeps every built-in command and
adds its own. Import `github.com/block/spectre` and call `spectre.Main` with
options:

```go
package main

import "github.com/block/spectre"

func main() {
	spectre.Main(
		spectre.WithCommand("image", "Build a Docker image.", &ImageCommand{}),
		spectre.WithTemplateRepo("git+ssh://github.com/example/spectre-templates"),
		spectre.WithServerURL("http://spectre.internal:50070"),
	)
}
```

- `WithCommand` adds a top-level command. Its flags work like built-in flags,
  including environment variables and the config file.
- `WithTemplateRepo` sets the default template repository for `spectre init`.
- `WithServerURL` sets the default `--server-url`.
- `WithCollectorServers` sets the collector servers `spectre status` calls by
  default, such as every deployment's server. Pass it after `WithServerURL`, which also sets
  them.
- `WithKongOptions` passes options to the command-line parser, such as
  `kong.Vars{"version": ...}` to set the `--version` string.
