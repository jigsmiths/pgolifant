# pgolifant

`olifant` runs `psql` for you and saves every query: its SQL, plan, timing and error. The next time the same
query runs, it shows how long it took before. It is made for tuning slow queries over many sessions, by you or by
Claude Code.

## Install

```sh
brew install jigsmiths/tap/pgolifant   # once a release exists
just install                           # from a checkout
```

It needs `psql` in `PATH`.

## Use

`olifant psql` takes the same arguments as `psql`. Its own options go first.

```sh
olifant psql service=prod-assets -c "explain (analyze, buffers) select ..."
olifant psql --note "after index on created_at" service=prod-assets -f query.sql
olifant psql service=dev-assets            # interactive
```

After a command or file, olifant compares each query with its earlier runs:

```
olifant: run 12 took 85 ms; last time 2.31 s (run 9, 2026-12-22 16:40), best of 3 earlier: 1.90 s
```

It adds `different values` after the date when the earlier run had other literals, such as another `OFFSET`.

Look at the history:

```sh
olifant history                # the latest runs
olifant history 12             # every run of the same query as run 12
olifant search orders index    # runs whose SQL or note has all these words
olifant show 12                # the SQL and plan of run 12
olifant diff 9 12              # what changed between runs 9 and 12
olifant diff 12                # run 12 against the run of the same query before it
```

`olifant history 12` has a `VALUES` column that says whether each run had the `same` values as run 12 or they
`differ`. The lists leave out psql's own `pg_catalog` queries and any `SET` of `statement_timeout` or
`default_transaction_read_only = on`, which olifant already sets. Add `--all` to see them.

`olifant diff` puts two runs side by side and then shows how the plan changed:

```
          run 9                   run 12
when      2026-12-22 16:40        2026-12-23 09:15
target    prod-assets/assets      prod-assets/assets
time      2.31 s                  85 ms  27x faster
buffers   51200 hit, 9800 read    412 hit, 0 read
read I/O  1.90 s                  -
filtered  480000 rows             35 rows
values    same

 Limit
-  ->  Seq Scan on orders o
+  ->  Index Scan using ix_orders_created_at on orders o
+        Index Cond: (created_at >= ?::timestamp with time zone)
         Filter: (state = ?::text)
```

The time of a run depends on what was in the cache. Compare `buffers` and `filtered` before you trust `time`.
Both rows need `EXPLAIN (ANALYZE, BUFFERS)`. `filtered` adds up the `Rows Removed by Filter` lines as printed.
PostgreSQL prints an average per loop for a node that ran in a loop. The plan diff leaves out costs, timings and
counts, so it marks a line with `-` or `+` only when its node, index or condition changed. olifant compares a
JSON plan line by line, numbers included.

| Option | Meaning |
| --- | --- |
| `--write` | Allow writes. The default is read-only |
| `--timeout 10m` | Statement timeout. The default is `5m` |
| `--no-timeout` | No statement timeout |
| `--target NAME` | Name of the server in the history |
| `--note TEXT` | Save a note with each query |
| `--keep-values` | Save literals and comments instead of masking them |
| `--no-summary` | Do not compare with earlier runs |

| Variable | Meaning |
| --- | --- |
| `OLIFANT_DB` | History file. The default is `~/.local/share/olifant/history.db` |
| `OLIFANT_TARGET` | Same as `--target` |
| `OLIFANT_TIMEOUT` | Same as `--timeout` |
| `OLIFANT_PSQL` | The `psql` to run |

## What is saved

- olifant saves the SQL with literals replaced by `?` and comments removed. Both can hold customer data.
- It saves a 32-bit hash of the literals, to tell runs with different values apart. Someone with the history
  file could use it to check a guess at the values.
- It saves the plan of an `EXPLAIN` with the same masking, in the text and JSON formats only.
- It saves the time the client waited, the server's execution time from `EXPLAIN ANALYZE`, and the row count.
- It saves the error code. It drops the message for data errors, raised exceptions and syntax errors, because
  PostgreSQL quotes a value in those.
- It never saves result rows.

Two runs count as the same query when they have the same SQL apart from values, layout and the `EXPLAIN` prefix,
on the same target and database. The target is the service name if you connect with `service=`, otherwise
`host:port`. Set `--target` if two servers share an address, such as tunnels on the same local port.

The history file is not encrypted. `--keep-values` saves everything as typed.

## Read-only by default

olifant adds `default_transaction_read_only=on` and a statement timeout to each connection. They prevent
accidents. They are not a security boundary, because SQL such as `SET` can turn them off.

## Claude Code

Add the hook to `~/.claude/settings.json`. It blocks direct `psql` calls, blocks `olifant psql` without a
`--note`, and asks before `--write`. It only affects Claude, so you can still run `olifant psql` without a note.

```json
{
  "hooks": {
    "PreToolUse": [
      { "matcher": "Bash", "hooks": [{ "type": "command", "command": "olifant hook" }] }
    ]
  }
}
```

Add this to `CLAUDE.md`:

```markdown
Run SQL with `olifant psql`, never `psql`. It takes the same arguments and records each query and plan.
Before tuning a query, run `olifant search <words>` and `olifant history <id>` to see what was tried.
Add `--note` to every run. olifant masks the values, so the note is the only record of them. Put in it the
org or tenant, any other value that changes the result, and what you changed since the last attempt, such as
`--note "org 1234, 30 days, after index on created_at"`.
Don't `SET statement_timeout` or `default_transaction_read_only`. olifant sets both. Use `--timeout` to change
the timeout.
```

Search matches notes, so `olifant search "org 1234"` finds the runs for one org. olifant compares runs with
different values as the same query. It marks that comparison `different values`, so check the note of the
earlier run before you trust the comparison.

The hook reads the command line only. It cannot see a script that starts `psql` itself, so make such a script
call `olifant psql`. When Claude Code started it, `olifant psql` stops with an error if it has no note, in a
script too.

## How it works

1. olifant works out where `psql` would connect, from the arguments, service file, environment and password file.
2. It listens on `127.0.0.1` and connects to the server with your TLS settings.
3. It starts the real `psql`, pointed at that proxy. The output is `psql`'s own.
4. The proxy matches each statement to its result and saves it to SQLite.

## Limits

- `sslmode=allow` only tries a plain connection. olifant does not support certificate revocation lists or GSSAPI.
- olifant saves several statements in one message, such as `-c "select 1; select 2"`, as one run.
- While `psql` runs, any local program can connect through the proxy. The server still asks for a password.
- `\connect` to another host leaves the proxy, so those queries are not saved. Read-only mode still applies.

## Develop

```sh
just check   # format check, lint and tests, as CI runs them
```

The end-to-end tests start their own PostgreSQL server and skip without one. Set `OLIFANT_TEST_PGBIN` to a
PostgreSQL `bin` folder to choose the version, and `OLIFANT_TEST_PSQL` to test with another `psql`.
