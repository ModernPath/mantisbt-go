"""Start the synthetic report-and-triage workspace for the webinar."""

from pathlib import Path
import secrets
import tempfile
from threading import Event

import projects
from workspace_queue import seed_redirect


def main():
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(18)
    with tempfile.TemporaryDirectory(prefix="mantis-pilot-demo-") as directory:
        with projects.database_fixture(dsn) as (schema, app_dsn):
            seed_redirect(dsn, schema)
            projects.psql(
                dsn,
                f"""INSERT INTO {schema}.project_actor_roles (actor_id, role_level)
                    VALUES ('fixture-pilot', 25);
                    INSERT INTO {schema}.issue_history (issue_id, actor_id, event_type, created_at)
                    SELECT id, reporter_id, 'issue_created', created_at
                    FROM {schema}.issues WHERE reporter_id = 'fixture-pilot';""",
            )
            with projects.running_server(Path(directory), password, app_dsn) as base:
                print(f"Sign in at {base}/workspace/sign-in", flush=True)
                print(f"Disposable login: pilot / {password}", flush=True)
                print("Choose Public Intake, then Report issue. Press Ctrl-C to stop the demo.", flush=True)
                try:
                    Event().wait()
                except KeyboardInterrupt:
                    pass


if __name__ == "__main__":
    main()
