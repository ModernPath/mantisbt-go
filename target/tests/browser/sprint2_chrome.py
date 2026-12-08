"""Run Sprint 2 Chrome replay and comparator-break checks against a live HTTPS + PostgreSQL fixture."""

from pathlib import Path
import secrets
import tempfile

import projects
import account_preferences_replay
import account_recovery_replay


def main() -> None:
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory() as directory:
        with projects.database_fixture(dsn) as (_, app_dsn):
            with projects.running_server(Path(directory), password, app_dsn) as base:
                # Epic 957: Account preferences replay + comparator break.
                account_preferences_replay.run_replay(base, "pilot", password)
                try:
                    account_preferences_replay.run_replay(base, "pilot", password, break_expected=True)
                except AssertionError as exc:
                    print(f"account_preferences_break: comparator rejected mismatch ({exc})")
                else:
                    raise AssertionError("account_preferences_break did not fail as expected")

                # Epic 956: Account recovery/password replay + comparator break.
                account_recovery_replay.run_replay(base, "pilot", password, "rotated-pass-1")
                try:
                    account_recovery_replay.run_replay(base, "pilot", "rotated-pass-1", password, break_expected=True)
                except AssertionError as exc:
                    print(f"account_recovery_break: comparator rejected mismatch ({exc})")
                else:
                    raise AssertionError("account_recovery_break did not fail as expected")
                print("Sprint 2 Chrome replay and break checks passed.")


if __name__ == "__main__":
    main()
