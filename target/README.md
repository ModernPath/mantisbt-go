# Target application

The [target architecture draft](../README.md#architecture) proposes one Go application with domain services, browser and API adapters, and PostgreSQL. It describes the package layout, data ownership, and the issue-reporting slice that will exercise the boundaries.

Open the [interactive HTML prototype](prototype/index.html) in a browser. Start on MAN-142, choose **Review with AI**, inspect MAN-137, then choose **Link duplicate** and check Activity. You can also report a new issue, search existing ones, and change an issue's status. The prototype uses synthetic issues, browser-local state, and simulated AI. Use **Reset demo** to restore the initial fixture before a walkthrough.

The [API and services plan](../README.md#domain-mapping) maps each prototype interaction to its Go service and proposed HTTP contract.

## Go pilot workspace

From this directory, run `go test ./...`. The HTTPS workspace accepts a local
certificate, private key, and a JSON file of synthetic accounts:

```sh
go run ./cmd/mantis -listen 127.0.0.1:8443 -authority localhost:8443 \
  -tls-cert /path/to/local.crt -tls-key /path/to/local.key \
  -accounts /path/to/synthetic-accounts.json
```

Open `https://localhost:8443/workspace/sign-in`. The accounts file is an array
with `id`, `username`, optional `display_name`, `bcrypt`, `enabled` and
optional `access_level` fields. `access_level` is the account's global access
level: 10, 25, 40, 55, 70 or 90. Any other value, including `0` or `null`,
refuses startup. An enabled account with 90 (Administrator) may open the
diagnostics pages; the level grants no project access.
Use disposable accounts with bcrypt cost 12. Generate the certificate and
verification material outside the repository. The pilot stores sessions in
memory and expires them after eight hours.

## Prepare a PostgreSQL-backed workspace

Build the application once from this directory. The binary includes the
ordered SQL migrations and records each committed version and checksum.
Provision a PostgreSQL 16 database with one named application schema, a
non-superuser migration login that owns the schema, and a separate runtime
login. Supply the connection strings through your deployment environment.
Both must set `search_path` to the same single schema named in
`MANTIS_APPLICATION_SCHEMA`.

```sh
go build -o mantis ./cmd/mantis
export MANTIS_APPLICATION_SCHEMA=mantis_app
./mantis migrate plan
./mantis migrate apply
```

Set `MANTIS_MIGRATION_DATABASE_URL` to the migration role connection before
running those commands. `plan` is read-only. `apply` commits one packaged
schema change and its ledger entry at a time. If a step fails, correct that
step's cause and rerun `apply`. It resumes at the first uncommitted version.
Use the same commands to upgrade a schema previously installed with the
packaged runner. An existing populated schema without a migration ledger
requires a separately reviewed reconciliation before this application can
start against it.

Under the migration role, load synthetic projects, memberships and categories
for the disposable demo. Give the runtime login the application permissions
directly. The baseline uses schema `USAGE`, table `SELECT`, issue and history
inserts, submission-receipt inserts, usage of the history identity sequence,
and `INSERT (actor_id, scope, filter)` plus `UPDATE (filter)` on
`workspace_working_filters`. Keep schema ownership and `CREATE`, application
object ownership, table `TRIGGER`, and migration-ledger write privileges with
the migration side. The runtime login needs no role memberships.

Set `MANTIS_PILOT_DATABASE_URL` to the runtime connection and launch the same
binary with the HTTPS arguments shown above. The application checks the
schema, packaged ledger and runtime privileges before binding HTTPS. Open
`https://localhost:8443/` to enter the workspace. A signed-out browser follows
the existing sign-in flow. The automated demo in `tests/run.sh --demo` provisions
its own isolated database and applies the same packaged migrations.

## Diagnose a deployment

An Administrator opens Installation Information at `/workspace/admin`, with
links to Check Installation (`/workspace/admin/check`) and Database Statistics
(`/workspace/admin/statistics`). Other signed-in actors receive 403; the pages
exist only with a database configured. Check Installation runs the checks in
the order configuration, database connection, application schema, migration
ledger, runtime role and grants, required stores and attachments. A failed
check stops the later families. It lists failed checks and warnings, and
**Show passed tests** and **Show verbose error messages** add passing checks
and error detail. One run stops after 300 seconds. Database Statistics counts
the application stores and the migration ledger in one snapshot and stops
after 10 seconds.

Operators get the same output from the artifact, with the runtime URL and
schema in the environment:

```sh
./mantis diagnose [--passed] [--verbose]   # exit 1 when the verdict is failed
./mantis diagnose info                     # adds the schema and artifact path
./mantis diagnose counts                   # exit 1 when a store failed or timed out
```

`GET /readyz` needs no session and must use the canonical host. It answers
200 `ready` or 503 `not ready` from the startup readiness checks within 2
seconds; concurrent probes share one check. Without a database it answers
`ready`.

Each running diagnostics page, readiness check or workspace request holds one
pooled database connection. The pool defaults to the greater of 4 and the
number of CPUs. Set `pool_max_conns` in `MANTIS_PILOT_DATABASE_URL` (for
example `...&pool_max_conns=10`) above the number of diagnostics runs you
expect at once, so that `/readyz` can still acquire a connection.

Seed a verified actor's base role or owning-project membership role for the
compatibility policy. The defaults are Reporter (25) for persistent or saved
filters, Developer (55) to read another user's private note, and Manager (70)
for summary.

`MANTIS_PILOT_COMPAT_PAGE_SIZE` selects the configured compatibility page
size and defaults to 20. Use 0 for all results. `MANTIS_PILOT_COMPAT_STICKY`
enables sticky-first ordering. `MANTIS_PILOT_COMPAT_TAG_SEPARATOR`
sets the tag separator for compatibility filters and defaults to a comma.
Reporter and handler sorts use account usernames by default. Set
`MANTIS_PILOT_COMPAT_SHOW_REAL_NAME=true` to prefer the nonempty
`display_name` from the startup account file. For actors missing from that
file, the existing legacy alias supplies the `user` plus numeric ID label.
Unmapped actors share the `user` fallback, with issue ID breaking ties.
Handler labels affect order only where the current actor can see the handler.
The ordinary workspace keeps its fixed page size and uses URL-owned text
and status filters.
Set `MANTIS_PILOT_TYPED_FILTER_FIXTURE=true` only for the synthetic
registered-filter comparison. In that fixture the registered defaults apply
to the compatibility queue. The regular workspace needs no typed-probe setting.

Run the PostgreSQL tests with `MANTIS_PILOT_PG_DSN` pointing to an isolated
loopback fixture with schema and temporary role creation privileges.

Run `MANTIS_PILOT_BROWSER_CHANNEL=chrome ./tests/run.sh` for the integrated
local suite. It starts PostgreSQL 16 on loopback, runs Go race checks and
vet, and exercises the production HTTPS binary in Chrome. The browser
journeys cover project selection, membership revocation, issue report and
readback, queue navigation, filters and the linked comparison breaks.
[Browser test setup](tests/browser/README.md)

For a live synthetic walkthrough, run `./tests/run.sh --demo`. It prints the
loopback HTTPS URL and a new disposable login. Choose **Public Intake** and
report an issue. The workspace opens the saved report on page two, beyond
twenty older sticky issues. Stop the process with Ctrl-C to remove the
demo database.
