# SPECTRE

SPECTRE (Service Pair Execution Comparator for Traffic Response Equivalence) is a system for validating service migrations against real traffic. It runs a reference implementation and a candidate implementation in parallel, then compares their externally observable behaviour.

The reference implementation remains authoritative for client responses and side effects. The candidate runs in a network sandbox: SPECTRE intercepts its outbound requests, compares them with the reference implementation's requests, and replays the reference results without allowing the candidate to make real writes.

Semantic differences are captured for analysis and can be fed back into an LLM-assisted migration workflow. A candidate is quarantined when its behaviour diverges from the reference implementation.

SPECTRE is primarily intended for language and framework migrations, but the same approach can help validate dependency upgrades, service consolidation, and other behaviour-sensitive changes.

See [USAGE.md](USAGE.md) for how to run and configure SPECTRE, and the [design document](docs/design.md) for the proposed architecture and safety model.

## Try it

The repository runs a whole mirror of an [example service](examples/weather)
locally with `proctor`, as the [`Procfile`](Procfile) describes. The service is
part way through a migration from Python to Go: its forecast endpoint is
migrated, its endpoint that lists a user's saved locations has just been
migrated, and its endpoint that saves a location is next. Each part runs as its
own process, over unix sockets under `dist/sockets/`:

- `reference`, the Python service, which uses SQLAlchemy.
- `candidate`, the Go service, which uses raw SQL.
- `forecasts`, an HTTP forecast provider that both services call.
- `mysql`, a MySQL server in Docker, seeded with users and their saved locations.
- `proxy`, SPECTRE's mirror. It sends each client request on a migrated route
  to both services, compares their responses, and intercepts their calls to the
  forecast provider and MySQL.
- `server`, the SPECTRE server, which the mirror reports to. It serves a web
  page of what it hears at http://127.0.0.1:50070/.

Docker must be running. Start everything in one terminal:

```sh
proctor
```

Then run this in another terminal, step by step, with the web page open:

```sh
# 1. Ask for a forecast. The client gets the reference's answer, and the
#    candidate's is compared with it. The candidate's call to the forecast
#    provider is answered with the reference's response, so it never reaches it.
curl --unix-socket dist/sockets/ingress.sock 'http://ingress/v1/forecast?location=london'

# 2. List a user's saved locations. SQLAlchemy reads the user, then their
#    locations, while the Go service joins them in one statement.
#    examples/weather/spectre/scripts/locations.ts tells SPECTRE how the join
#    replaces the two statements, so the candidate gets rows built from the
#    reference's replies.
curl --unix-socket dist/sockets/ingress.sock http://ingress/v1/users/1/locations

# 3. Within a second, the page charts each route's requests for both sides,
#    in ingress and egress, and the mirror is healthy. The CLI shows the same.
spectre status

# 4. Save a location. Its route is still pending in the migration state, so
#    only the reference serves it and nothing is compared. The state names it as
#    the next step.
curl --unix-socket dist/sockets/ingress.sock -H 'Content-Type: application/json' \
  -d '{"label":"Cabin","location":"sydney"}' http://ingress/v1/users/3/locations
spectre next --state-file=examples/weather/spectre/state.toml

# 5. Take the SQL script away. Proctor restarts the proxy, and the candidate's
#    join now matches none of the reference's statements. After the match
#    window, about 5s, SPECTRE quarantines the candidate: it stops sending it
#    traffic until the mirror restarts.
mv examples/weather/spectre/scripts/locations.ts /tmp/
curl --unix-socket dist/sockets/ingress.sock http://ingress/v1/users/1/locations
spectre status    # egress is quarantined on the join

# 6. Put the script back, which restarts the proxy again, and clear the
#    recorded quarantine.
mv /tmp/locations.ts examples/weather/spectre/scripts/
spectre status clear --service=weather --environment=local
```

Then let a coding agent finish the migration, with `proctor` still running.
Install SPECTRE's [agent skills](skills) with `spectre skills install`, which
writes them to `~/.agents/skills`. For an agent that reads skills from another
directory, pass it with `--dir`, such as `--dir=~/.claude/skills`. From a shell
with Hermit activated, start the agent in `examples/weather` and ask it:

> Use the spectre-migrate skill to migrate the next node to the Go service in
> `go/`. The mirror is running: send requests through
> `../../dist/sockets/ingress.sock`, and check `spectre status`. Clear a
> quarantine you have fixed with `spectre status clear --service=weather
> --environment=local`. Do not commit.

The agent finds the endpoint that saves a location with `spectre next`, writes
it in Go, adds a comparison rule for it, and marks it migrated with `spectre
done`. Proctor restarts the candidate when the Go code changes and the proxy
when the state does, so SPECTRE compares the new route as soon as the agent is
done. The mirror's reports guide the agent to match the reference, down to the
statements SQLAlchemy sends to read back the row it saved. Check the result
yourself:

```sh
# The candidate's INSERT is answered with the reference's result, so the
# location is saved only once.
curl --unix-socket dist/sockets/ingress.sock -H 'Content-Type: application/json' \
  -d '{"label":"Beach","location":"sydney"}' http://ingress/v1/users/2/locations
spectre status    # POST /v1/users/{user_id}/locations is compared too
spectre next --state-file=examples/weather/spectre/state.toml    # every node is migrated
```

To start the migration again, run `git checkout -- examples/weather` and
`git clean -fd examples/weather`.
