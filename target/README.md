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
with `id`, `username`, optional `display_name`, `bcrypt`, `enabled`, optional
`protected` and optional `access_level` fields. A protected account may not
manage API tokens. `access_level` is the account's global access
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
`INSERT (actor_id, scope, filter)` plus `UPDATE (filter)` on
`workspace_working_filters`, and `INSERT`, `DELETE` plus
`UPDATE (last_used_at)` on `api_tokens`, and `SELECT`, `INSERT` plus `UPDATE` on
`scheduled_job_leases` and `scheduled_job_runs`. Keep schema ownership and `CREATE`, application
object ownership, table `TRIGGER`, and migration-ledger write privileges with
the migration side. The runtime login needs no role memberships.

For issue editing, grant the runtime `SELECT` on `project_issue_write_policies`,
column-level `UPDATE` on `issues(summary, description, steps,
additional_information, priority, assignee_id, status, legacy_status,
write_revision, updated_at)`, and `EXECUTE` on
`append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb)` in the application
schema. Keep direct access to `issue_changes`, `issue_change_fields` and
`issue_field_revisions` with the provisioning role. When granting `SELECT` to
all application tables for a disposable fixture, explicitly revoke it for
these protected tables.
For status changes and reopen, grant column-level `UPDATE` on `resolution`
and `legacy_resolution` and `EXECUTE` on
`append_issue_lifecycle_event(uuid,bigint,text)`. Keep direct access to the
private `issue_lifecycle_events` table with the provisioning role.
Guarded Resolve and Close also need `SELECT` on
`issue_relationship_projection` and `EXECUTE` on
`issue_dependency_has_unknown_relationship(uuid)`.

For relationship changes, grant runtime `SELECT` on `issue_relationships`,
`issue_relationship_projection`, and `issue_relationship_activity`,
`INSERT (source_issue_id,target_issue_id,relationship_type)`,
`UPDATE (relationship_type,version)`, and `DELETE` on `issue_relationships`.
Grant `INSERT` on `issue_relationship_activity` and `EXECUTE` on
`issue_relationship_pair_quarantined(uuid,uuid)`. Keep direct access to
`issue_relationship_import_rows` and `issue_relationship_quarantine` with
provisioning. Revoke broad fixture `SELECT` on both private tables.

For duplicate resolution, grant runtime `INSERT (issue_id,actor_id)` on
`issue_monitors` and `EXECUTE` on
`append_issue_duplicate_event(uuid,uuid,uuid,bigint)`.
For issue moves, grant the runtime role column-level `UPDATE` on
`project_id`, `category_id`, `version`, `fixed_in_version`, and
`target_version` on `issues`, `INSERT` and `DELETE` on
`issue_custom_filter_values`, and `EXECUTE` on
`append_issue_move_event(uuid,bigint,uuid,uuid)`. Keep both private event
tables with the provisioning role.

## API tokens

With the database configured, a signed-in account owner manages personal API
tokens at `https://localhost:8443/workspace/account/api-tokens`. A token
carries projects, the operations `issue-read` and `issue-report`, and an
optional expiry, a UTC date and time. The value is shown once; only its
SHA-256 digest is stored. The native API under `/api/` accepts only
`Authorization: Bearer <token>`: `POST /api/v1/users/me/token` creates a token
no wider and no longer-lived than the presenting one, and
`DELETE /api/v1/users/me/token/{token_id}` revokes one of the owner's tokens.
An account with `"protected": true` in the accounts file cannot manage tokens.

Set `MANTIS_PILOT_DATABASE_URL` to the runtime connection and launch the same
binary with the HTTPS arguments shown above. The application checks the
schema, packaged ledger and runtime privileges before binding HTTPS. Open
`https://localhost:8443/` to enter the workspace. A signed-out browser follows
the existing sign-in flow. The automated demo in `tests/run.sh --demo` provisions
its own isolated database and applies the same packaged migrations.

## Back up, restore and verify a deployment

`mantis recovery` proves that a backup restores to the same content before the
restored copy takes traffic. It runs as the migration role with
`MANTIS_MIGRATION_DATABASE_URL` and `MANTIS_APPLICATION_SCHEMA`, and runs
`pg_dump` from `MANTIS_PG_DUMP`, else from `PATH`. Use the PostgreSQL client
of the server's major version.

1. The database administrator creates the migration role and the runtime role
   in the target cluster, and an empty database in which the migration role
   may create schemas (`GRANT CREATE ON DATABASE <db> TO <migration role>`).
   Roles belong to the cluster, not to the backup.
2. Write the manifest and the backup with one command while the application
   keeps running:

   ```sh
   ./mantis recovery manifest --out recovery.json --backup recovery.dump
   ```

   It reads the schema in one read-only snapshot: the migration ledger, each
   table's record count and content digest, and each stored attachment's size
   and SHA-256. In the same snapshot it runs `pg_dump --format=custom` of the
   schema. The connection settings reach `pg_dump` in its environment, not on
   its command line. Both files appear only when both succeed. The manifest
   holds names, counts, IDs and digests, no content; keep it with the backup
   under the same access.
3. Restore as the migration role, with owners and grants as dumped:

   ```sh
   pg_restore --single-transaction --exit-on-error --dbname=<empty database> recovery.dump
   ```

   A missing role fails the restore as one transaction.
4. Point `MANTIS_MIGRATION_DATABASE_URL` at the restored database and verify:

   ```sh
   ./mantis recovery verify --manifest recovery.json
   ```

   It requires the packaged migration ledger, as startup does, then compares
   the ledger, every table and every attachment. It prints one `matched` line
   per table and one for the attachments, or names each differing table and
   attachment ID, and writes nothing.
5. Start the application against the restored database and check
   `GET /readyz`.

Both commands exit 0 on success, 1 on a failed check or a difference (with the
diagnostics category, such as `unreachable`, `schema mismatch` or
`ledger mismatch`) and 2 on usage or an unreadable manifest. A deploy is rolled
back by restoring the pre-upgrade backup: there are no down-migrations, and an
older artifact refuses a schema whose ledger is ahead of it. Recovery
objectives, backup scheduling and retention are not set here.

## Legacy scheduled work and extensions

The artifact carries the inventory of the legacy installation's scheduled
entry points and extensions at legacy revision `3c2f93d`: `scripts/cronjob.php`,
`scripts/send_emails.php` and the stock plugins MantisBT Formatting, Mantis
Graph, Gravatar and XML Import/Export. It needs no database or account file:

```sh
./mantis jobs inventory   # exit 1 when a row is incomplete
```

It prints the legacy revision, a header and one tab-separated row per entry:
its outcome, schedule and timezone, inputs, retry and side effects, owner and
disposition (replace, export or retire). A list prints as its lines joined by
` / `, an empty list as `(empty)`, and an entry-point fact on a plugin row as
`-`. A row with a blank field, no owner or another disposition exits 1 with
`inventory row <entry>: <field>` and prints no row. Site-specific plugins and
crontab entries of a production installation are not in the stock inventory.

## Run scheduled jobs

The operator's scheduler starts the due jobs from the same artifact, with the
runtime URL and schema in the environment, as legacy cron started
`scripts/cronjob.php`. There is no worker mode. For example, each minute:

```crontab
* * * * * MANTIS_PILOT_DATABASE_URL=... MANTIS_APPLICATION_SCHEMA=mantis_app /opt/mantis/mantis jobs run-due
```

```sh
./mantis jobs list   # each job's owner, replaced legacy entry, interval and state
```

Each job is a typed call to its owning service, registered in the composition
root (`cmd/mantis/jobs.go`) with an owner, the inventory entry it replaces, an
interval and a lease. No stock job is registered yet: the stock legacy
installation has no `EVENT_CRONJOB` callback, so `run-due` prints nothing and
exits 0 until an owning service registers its job. `run-due` and `list` first
validate the registry and exit 1 with `job <name>: <field>` for a duplicate
name, a blank owner, an interval or lease that is not positive, or a replaced
entry that is not in the packaged inventory. They then open the runtime
database with the same readiness checks as the server.

A job is due unless its latest attempt finished ok and started less than one
interval ago, or is still running within its lease. `run-due` takes each due
job's lease in registration order in one statement on the database clock, so
two runners never run two attempts of one job at the same time, and runs it
under a deadline of the lease end less a tenth of the lease (at most 5
seconds). It prints `<job>\tok` or `<job>\tfailed\t<category>` (`error`,
`panic`, `timeout` or `interrupted`) and exits 1 when any job failed. A failed
job is due again at the next run. A lease that ended without a finish is
taken over by the next `run-due`, which records the earlier attempt as
`abandoned`. SIGTERM or SIGINT starts no further job, cancels the running one,
records it as `interrupted` and exits 1. A job must honor its context: one that
ignores cancellation is recorded as `timeout` and can still be running when
another runner takes its lease.

`scheduled_job_leases` holds each job's latest attempt and
`scheduled_job_runs` one row per attempt with its runner, start, lease end,
finish, outcome and a message without connection settings. Runs are kept; no
retention applies yet. `list` prints the job, owner, replaced entry,
interval, last outcome (`-` before the first run), last start and next due
time in UTC (`now` when due), and `stale` for a lease that expired without a
finish.

## Rehearse a legacy import

The same binary extracts a legacy MantisBT PostgreSQL database at schema
version 215 into a staging bundle and loads it into the application schema.
This is a rehearsal on synthetic data, one source installation per schema.

```sh
./mantis import extract --source-instance KEY --projects 751,752 --out bundle
./mantis import load --bundle bundle --actor-map actors.json
./mantis import report --bundle bundle [--json]
```

`extract` connects with `MANTIS_LEGACY_DATABASE_URL`. Use a read-only login
with `SELECT` on the legacy project, hierarchy, membership, category, issue,
issue text, note, note text, history, relationship, monitor, file and config
tables, and on `mantis_user_table (id, username, enabled, access_level)` only.
Extraction refuses a role that can write any of them, a `database_version`
other than 215 and a project that does not exist. It also reads each ancestor
of a selected project. The bundle holds the projected rows, database-stored
attachment bytes, a manifest that does not depend on the extraction time, and
`receipt.json` with that time. Attachments stored on disk are manifest
exceptions without bytes.

`load` and `report` connect with `MANTIS_IMPORT_DATABASE_URL`, whose
`search_path` is `MANTIS_APPLICATION_SCHEMA`, as a dedicated `mantis_import`
login. The actor map is a JSON object from legacy account number to Go actor
ID; accounts are not loaded. Give the import login only:

- schema `USAGE`;
- `SELECT, INSERT` on `legacy_actor_aliases`, `projects`, `project_categories`,
  `project_members`, `issues`, `issue_history`, `issue_notes`,
  `issue_note_activity`, `issue_relationships`, `issue_monitors`,
  `issue_attachments`, `issue_attachment_activity` and
  `issue_attachment_source_aliases`;
- `USAGE` on the `issue_history`, `issue_note_activity` and
  `issue_attachment_activity` identity sequences;
- `SELECT, INSERT, UPDATE` on `migration_runs` and `migration_checkpoints`;
- `SELECT, INSERT` on `migration_key_map` and `migration_exceptions`.

The load refuses a superuser, a member of another role, the schema owner and a
role with `CREATE` on the schema. It holds a migration-writer lock, so a second
load exits nonzero, and it refuses a schema holding a run of the same source
instance with another transform version. It verifies every row against the
manifest before writing and commits batches of at most 500 rows (64 MiB of
attachment bytes) with their key-map entries and checkpoint. A stopped load
resumes after its last committed batch. A repeat load writes no domain row. A
changed source row is recorded as `changed after load`, and a Go row already
holding a legacy number or project name is a `conflict` that rolls back its
batch and exits nonzero. Rows that cannot load are held and listed by
`report` with their entity group, source key and reason. The runtime login
needs no grant on the `migration_` tables.

## Native API responses

Native responses under `/api/` carry `Cache-Control: no-store, no-cache,
must-revalidate, max-age=0` and a new `X-Request-Id` for each request. Responses
also carry `X-Mantis-Version` unless the service is offline. Release builds
can set the version with `-ldflags '-X main.version=<version>'`. The default
is `2.30.0-dev`.

Set `MANTIS_PILOT_OFFLINE=1` to return `503 service_offline` before token
authentication, or `MANTIS_PILOT_API_ENABLED=0` to return `503 api_disabled`
after successful bearer authentication. These controls are read at startup
and apply to the native API. `/readyz` retains its independent result.

`GET /api/v1/users/me` returns the authenticated owner's permitted profile
and the presenting token's ID, name, expiry and scope. Errors use `code` and
`message` with `fields` for applicable request validation errors. The request
ID stays in the response header. Native JSON request bodies are capped at
16,384 bytes. Collections using the page helpers accept one-based `page`
(default 1) and `per_page` from 1 to 250 (default 50). Page responses provide
`items`, `page`, `per_page` and `links` with effective parameters. A page past
the end has an empty `items` array and, when applicable, a previous link.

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

The Inspector note form needs column-level INSERT on
`issue_notes(issue_id, author_id, note, visibility, created_at)`,
INSERT on `issue_note_activity` and `issue_note_receipts`, and
column-level UPDATE on `issues(updated_at)`. Keep note policy and migrations under the
separate provisioning role. The default thresholds are Reporter (25) to
add a public or private note and Manager (70) to add a note to a resolved
or closed issue. Configure the owning project via `issue_note_policies`.

Note editing also needs INSERT on `issue_note_revisions` and column-level
UPDATE on `issue_notes(note, version, edited_at)`. Exclude
`issue_note_revisions` from the runtime's SELECT, UPDATE and DELETE grants.
If provisioning uses blanket table SELECT grants, revoke SELECT on that
table before starting the service. The default owner and other-user edit
thresholds are Developer (55) and use the owning project's note policies.

The visibility action also needs column-level UPDATE on `issue_notes(visibility, version)`.
Its default threshold is Updater (40), and changing another author's note also
requires the project's edit threshold for other authors.

Note removal also needs UPDATE on `issue_notes(retired_at)` and DELETE on
`issue_attachments`. The workspace command removes only the attachments
owned by the retired note in the same issue. Keep source identity columns
and protected revisions under the separate provisioning role.

Give the runtime login direct SELECT on `issue_attachments` for issue
detail and downloads. The Inspector and the download route both check
current issue and note access. The download serves the stored bytes as a
file attachment. This read path needs no attachment table write grants.

Existing-parent uploads also need direct SELECT on
`issue_attachment_upload_policies`, `issue_attachment_upload_receipts`, and
`issue_attachment_activity`. Grant INSERT on `issue_attachments`,
`issue_attachment_upload_receipts`, and `issue_attachment_activity`, plus
USAGE on the attachment activity identity sequence. Keep upload policy writes
under the provisioning role. Its ordinary INSERT, UPDATE and DELETE commands
on the relevant project, membership and policy tables take the exclusive
authorization guard through the migration-installed database triggers.

An eligible workspace client GETs `/workspace/api/issues/{issueId}/attachments`
with optional `note_id` to obtain the signed form token, submission key, and
current limits. Submit both values and any selected note ID with the repeated
`files` parts of a same-origin multipart POST to the collection route.
The response lists each stored file ID, filename, media type and byte count.
An identical, still-authorized retry returns the saved batch. The project
default is ten files of at most 5 MiB each, with SVG extensions denied.

Attachment removal uses the same guarded project policy. The default removal
threshold is Developer (55), with the uploader exception disabled. Configure
`remove_threshold` and `allow_owner_remove` in
`issue_attachment_upload_policies`. The runtime needs no grants on
`issue_attachment_source_aliases` and cannot update the issue status
generation. Keep source aliases under the separate provisioning role.
The Inspector confirms a single file before removal. API consumers obtain the
short-lived confirmation at `/removal-confirmation` on the attachment URL and
send it in the `X-Mantis-Attachment-Confirmation` header on DELETE.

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
