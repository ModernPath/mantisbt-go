# MantisBT in Go

**MantisBT in Go** is a ModernPath showcase that takes selected workflows from the PHP MantisBT issue tracker and builds them in a Go application backed by PostgreSQL. The first runnable pilot covers the Reporter’s path from sign-in through project selection, issue submission, readback, and queue filtering. The repository also contains the interactive design prototype for the broader workspace. [Upstream MantisBT](https://github.com/mantisbt/mantisbt)

[Run the full Go walkthrough](#run-the-full-go-walkthrough) · [Open the prototype source](target/prototype/index.html) · [Browse the runnable Go pilot](https://github.com/ModernPath/mantisbt-go/tree/pilot/go-reporting/target)

## What we did

1. Analyzed the legacy architecture, data relationships, and entry points with ModernPath. Identified where the PHP browser UI, REST API, and SOAP API share issue behavior.
2. Recovered requirements from the legacy code and existing tests. Followed observable flows in Chrome and captured their effects in a disposable PostgreSQL fixture. Kept screenshots, behavioral observations, and execution evidence separate.
3. Designed a modular monolith with Go domain services behind HTTP adapters and a single PostgreSQL database. Mapped legacy capabilities to domain owners before implementing the pilot.
4. Built a browser-local HTML prototype to test the redesigned workspace and the maintainer’s AI review interaction. Implemented the reporting pilot through the real Go HTTPS routes, with PostgreSQL integration tests and browser replays of selected legacy behavior.
5. Rehearsed later migration slices with synthetic data, including imported issue conversations, note and attachment visibility, and AI-assisted duplicate triage. The runnable pilot branch delivers the reporting workflow. The broader behaviors below describe the target design and follow-on work.

## Architecture

The pilot is a single Go binary. Server-rendered HTML and workspace JSON handlers translate requests into typed operations. Domain packages own their access rules and transaction boundaries. PostgreSQL adapters implement the persistence contracts, and ordered migrations build the schema. [Go HTTP package](https://pkg.go.dev/net/http)

```mermaid
flowchart LR
    B[Browser and workspace API] --> W[Go HTTP adapters]
    W --> I[Identity]
    W --> P[Projects]
    W --> U[Issues]
    W --> R[Reporting]
    P --> D[(PostgreSQL)]
    U --> D
    R --> D
```

| Package | Responsibility |
| --- | --- |
| `target/cmd/mantis` | Compose the domain services, storage adapters, and HTTPS workspace. |
| `target/internal/identity` | Verify credentials, bind browser sessions to the actor, and revoke them on sign-out. |
| `target/internal/projects` | Resolve accessible projects, memberships, category options, and report defaults. |
| `target/internal/issues` | Validate reports, atomically persist an issue and its creation event, and authorize saved-issue reads. Retry receipts prevent repeated submissions from creating a second report. |
| `target/internal/reporting` | Read authorized queues and their counts, handle paging and navigation, and apply ordinary and compatibility filters. |
| `target/internal/transport/web` | Handle HTML forms and workspace JSON, enforce origin and form checks, and return scoped responses. |
| `target/migrations` | Define the PostgreSQL tables and indexes for the pilot. |

## Domain mapping

| Legacy concept | Go target pattern | Delivery status |
| --- | --- | --- |
| **Bugs and bug text** (`bug`, `bug_text`) | Issues owns the report and its long-form text. It stores summary, description, reproduction steps, and additional information with the issue. The workspace uses an opaque canonical ID and can retain source IDs for selected migration and compatibility flows. | Report and authorized readback run in the pilot. |
| **Bugnotes** (`bugnote`, `bugnote_text`) | A note belongs to an issue and carries its author and visibility. Read the parent’s scope before projecting notes. Attachment visibility follows the owning issue or note. Writes and attributed activity use one transaction where the operation requires it. | Visibility and conversation were exercised in follow-on migration rehearsals. Full note and attachment management is later scope. |
| **Issue lifecycle** | Issues owns creation, status and resolution rules, assignment, relationships, and their history. Projects supplies eligible categories and project policy. Reporting reads the resulting authorized state. | Creation, initial status and resolution, and history readback run in the pilot. Broader lifecycle writes and relationship actions are follow-on slices. |
| **Monitoring** (`bug_monitor`) | Issue followers are an Issues responsibility. Reporting can use authorized follow-up facts. Notification delivery and retries belong behind a separate adapter. | Follow and unfollow workflows, notification behavior, and integration compatibility are later scope. |
| **AI-assisted triage** | A triage service proposes an action using only evidence the requester can read. A maintainer can inspect, dismiss, or explicitly approve a proposal. Approval goes through the Issues operation and writes normal relationship history. | The prototype simulates this interaction. A separate local Go rehearsal exercised a deterministic provider and explicit approval. Production model evaluation and rollout remain open. |

The pilot focuses on the reporting and readback boundary. Legacy installation and upgrades, extension behavior, broad REST and SOAP compatibility, and production deployment require their own migration and acceptance work.

## Run the full Go walkthrough

This branch runs the implemented Go workspace journeys on a fresh synthetic PostgreSQL database. It covers sign-in and report continuation, project selection, report history and search, linked legacy issue IDs, imported conversations, note and attachment visibility, and human-approved duplicate triage with ordinary issue history.

```sh
git clone --branch demo/full-app https://github.com/ModernPath/mantisbt-go.git
cd mantisbt-go
python3 target/tests/demo/full_app.py
```

The launcher prints loopback HTTPS links and disposable fixture sign-ins. It uses Python 3, Go, Docker with PostgreSQL 16, and OpenSSL. Run with `--check` for the HTTPS smoke test. The provider returns deterministic local suggestions. Broader administration, integrations, production migration, and external AI evaluation are later work. [Launcher guide](target/tests/demo/README.md)

## Run the pilot

The pilot branch contains the Go application and its test runner. Use Go 1.25.6, Docker, Python 3, OpenSSL, and the PostgreSQL client tools (`psql` and `pg_isready`).

```sh
git clone --branch pilot/go-reporting https://github.com/ModernPath/mantisbt-go.git
cd mantisbt-go/target
./tests/run.sh --demo
```

The launcher prints a loopback HTTPS URL and disposable login credentials. Sign in, choose **Public Intake**, and submit a report to see the saved issue and its history. Stop the launcher with Ctrl-C to remove the disposable database.

For Go package tests and the integrated replay suite, run:

```sh
go test ./...
python3 -m pip install playwright==1.55.0
python3 -m playwright install chromium
./tests/run.sh
```

The integrated runner starts disposable PostgreSQL, runs the Go race tests and vet, and exercises the normal HTTPS server in Chromium. It compares selected legacy behaviors and checks that altered expectations are detected. GitHub Actions uses the same runner and retains a receipt with the tested Git revision and named results. [Pilot verification runs](https://github.com/ModernPath/mantisbt-go/actions/workflows/pilot-verification.yml)

## License and attribution

MantisBT and its upstream contributors provide the legacy implementation used as the behavioral reference. This modernization showcase is distributed under the GNU General Public License, version 2 or later. [License](LICENSE) · [Upstream licensing metadata](https://github.com/mantisbt/mantisbt/blob/master/composer.json)
