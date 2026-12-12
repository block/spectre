# Weather service migration

An example of a service part way through a migration from Python to Go with
SPECTRE. The repository's [`Procfile`](../../Procfile) runs it as a mirror, and
the [Try it](../../README.md#try-it) section walks through it.

The service serves three endpoints:

| Endpoint | Python reference | Go candidate |
| --- | --- | --- |
| `GET /v1/forecast?location=` | Calls the forecast provider. | Migrated. |
| `GET /v1/users/{user_id}/locations` | Reads a user and their saved locations with SQLAlchemy. | Migrated in the current step, with raw SQL. |
| `POST /v1/users/{user_id}/locations` | Saves a location with SQLAlchemy. | Not migrated yet. |

- [`python`](python) is the reference: Flask, SQLAlchemy and PyMySQL, run with
  gunicorn.
- [`go`](go) is the candidate: `net/http` and `database/sql`.
- [`db/schema.sql`](db/schema.sql) creates and seeds the database.
- [`spectre/state.toml`](spectre/state.toml) is the migration plan. It was
  written with the `spectre-plan` skill, and each node marked migrated with
  `spectre done`, which writes its layout. `spectre next
  --state-file=examples/weather/spectre/state.toml` names the next step.
- [`spectre/scripts`](spectre/scripts) and [`spectre/schema`](spectre/schema)
  tell SPECTRE how to compare the two services.

Both services copy the `spectre_request_id` from each request's baggage into a
comment on their SQL statements, so SPECTRE can pair them. The Python service
does it with a SQLAlchemy event hook.

The services read the same data differently. SQLAlchemy reads the user, then
lazily loads their locations, while the Go service joins them in one statement.
[`locations.ts`](spectre/scripts/locations.ts) tells SPECTRE that the join
replaces the two statements, and builds its rows from the reference's replies.
It also ignores the statements SQLAlchemy sends when it first connects.

Matching the reference took two changes to the candidate as well:

- It reads in a transaction that it rolls back, as a SQLAlchemy session does,
  because SPECTRE compares transactions.
- It connects with the server's default collation, as PyMySQL does, because
  SPECTRE compares the session each statement runs under.
