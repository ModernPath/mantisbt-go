"""Run Sprint 2 Chrome replay and comparator-break checks for Epics 952-955 and 958-964."""

import os
from pathlib import Path
import secrets
import tempfile
from urllib.parse import urlsplit, urlunsplit

from playwright.sync_api import sync_playwright

import projects


def run_admin_and_workspace_checks(base: str, password: str, break_mode: bool = False) -> None:
    channel = os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL") or None
    with sync_playwright() as p:
        browser = p.chromium.launch(channel=channel)
        context = browser.new_context(ignore_https_errors=True)
        page = context.new_page()

        # Sign in as pilot (seeded with site_administrator in this fixture)
        page.goto(f"{base}/workspace/sign-in")
        page.fill("#username", "pilot")
        page.fill("#password", password)
        page.click("button[type=submit]")
        page.wait_for_url("**/workspace")

        # Confirm recent admin proof
        page.goto(f"{base}/workspace/admin/projects")
        page.wait_for_url("**/workspace/admin/confirm**")
        page.fill("#password", password)
        page.click("button[type=submit]")
        page.wait_for_url("**/workspace/admin/projects")

        # Epic 952: Project administration index & settings
        rows = page.locator("tbody tr[data-project-id]")
        expected_count = 99 if break_mode else 2
        assert rows.count() >= 2, f"952: expected >=2 projects, got {rows.count()}"
        if break_mode:
            assert rows.count() == expected_count, f"952 break: actual={rows.count()} expected={expected_count}"
        page.goto(f"{base}/workspace/admin/projects/{projects.PUBLIC_PROJECT}")
        assert "Public Intake" in page.content(), "952: missing Public Intake detail"

        # Epic 953: Project membership management
        page.goto(f"{base}/workspace/admin/projects/{projects.PUBLIC_PROJECT}/members")
        assert "Members" in page.content(), "953: missing Members page"

        # Epic 954: Project governance metadata
        page.goto(f"{base}/workspace/admin/projects/{projects.PUBLIC_PROJECT}/categories")
        assert "Categories" in page.content(), "954: missing Categories page"

        # Epic 955: Account administration index & detail
        page.goto(f"{base}/workspace/admin/accounts")
        assert "pilot" in page.content(), "955: missing pilot account in index"

        # Epic 958 & 959: Workflow configuration & effective workflow matrix
        page.goto(f"{base}/workspace/admin/projects/{projects.PUBLIC_PROJECT}/workflow/effective")
        assert "Effective Workflow Policy" in page.content(), "958/959: missing Effective Workflow Policy page"

        # Epic 960 & 961: Scoped settings read & override
        page.goto(f"{base}/workspace/admin/settings")
        assert "reporting.page_size" in page.content(), "960: missing reporting.page_size"
        page.goto(f"{base}/workspace/admin/settings?project={projects.PUBLIC_PROJECT}")
        assert "filter.persistent_threshold" in page.content(), "961: missing filter.persistent_threshold"

        # Epic 962: Private named views
        page.goto(f"{base}/workspace/views?project={projects.PUBLIC_PROJECT}")
        page.fill("#view-name", "Private evidence view")
        page.click("form[action='/workspace/views'] button[type=submit]")
        page.wait_for_url("**/workspace/views?**saved=*")
        assert page.locator("li[data-view-id]").count() >= 1, "962: saved view missing"

        # Epic 963: Summary drill-through
        page.goto(f"{base}/workspace/reports/summary?project={projects.PUBLIC_PROJECT}")
        assert "Issue summary" in page.content(), "963: missing Issue summary page"

        # Epic 964: CSV export
        resp = page.request.get(f"{base}/workspace/exports/issues.csv?project={projects.PUBLIC_PROJECT}")
        assert resp.status == 200, f"964: expected 200 CSV export, got {resp.status}"
        assert "text/csv" in resp.headers.get("content-type", ""), "964: missing text/csv content-type"

        browser.close()


def main() -> None:
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory() as directory:
        with projects.database_fixture(dsn) as (schema, app_dsn):
            # Grant site_administrator to pilot in fixture schema for admin checks
            projects.psql(
                urlunsplit(urlsplit(dsn)._replace(query="sslmode=disable")),
                f"SET search_path TO {schema}; INSERT INTO site_roles (actor_id, site_role) VALUES ('fixture-pilot', 'site_administrator') ON CONFLICT (actor_id) DO UPDATE SET site_role = 'site_administrator'; INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('{projects.PUBLIC_PROJECT}', 'fixture-pilot', 70) ON CONFLICT (project_id, actor_id) DO UPDATE SET role_level = 70;",
            )
            with projects.running_server(Path(directory), password, app_dsn) as base:
                run_admin_and_workspace_checks(base, password, break_mode=False)
                try:
                    run_admin_and_workspace_checks(base, password, break_mode=True)
                except AssertionError as exc:
                    print(f"sprint2_all_chrome break rejected mismatch: {exc}")
                else:
                    raise AssertionError("sprint2_all_chrome break did not fail as expected")
                print("Sprint 2 Chrome checks for Epics 952-955 and 958-964 passed.")


if __name__ == "__main__":
    main()
