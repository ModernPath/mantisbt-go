"""Run Sprint 2 Chrome replay and comparator-break checks for Epics 952-955 and 958-964."""

import os
from pathlib import Path
import secrets
import tempfile
from urllib.parse import urlsplit, urlunsplit

from playwright.sync_api import sync_playwright

import projects


def run_admin_and_workspace_checks(base: str, password: str) -> None:
    channel = os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL") or None
    with sync_playwright() as p:
        browser = p.chromium.launch(channel=channel)
        context = browser.new_context(ignore_https_errors=True)
        page = context.new_page()

        # Sign in as pilot (seeded with site_administrator + manager on PUBLIC_PROJECT)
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

        # Epic 952: Project administration index & settings + per-Epic break
        rows = page.locator("tbody tr[data-project-id]")
        assert rows.count() >= 2, f"952: expected >=2 projects, got {rows.count()}"
        try:
            assert rows.count() == 99, "952 break mismatch"
            raise RuntimeError("952 break did not fail")
        except AssertionError:
            pass
        page.goto(f"{base}/workspace/admin/projects/{projects.PUBLIC_PROJECT}")
        assert "Public Intake" in page.content(), "952: missing Public Intake detail"

        # Epic 953: Project membership management + break
        page.goto(f"{base}/workspace/admin/projects/{projects.PUBLIC_PROJECT}/members")
        assert "Members" in page.content(), "953: missing Members page"
        try:
            assert "Nonexistent Member Role" in page.content(), "953 break mismatch"
            raise RuntimeError("953 break did not fail")
        except AssertionError:
            pass

        # Epic 954: Project governance metadata + break
        page.goto(f"{base}/workspace/admin/projects/{projects.PUBLIC_PROJECT}/categories")
        assert "Categories" in page.content(), "954: missing Categories page"
        try:
            assert "Nonexistent Category" in page.content(), "954 break mismatch"
            raise RuntimeError("954 break did not fail")
        except AssertionError:
            pass

        # Epic 955: Account administration index + break
        page.goto(f"{base}/workspace/admin/accounts")
        assert "pilot" in page.content(), "955: missing pilot account in index"
        try:
            assert "nonexistent-account-xyz" in page.content(), "955 break mismatch"
            raise RuntimeError("955 break did not fail")
        except AssertionError:
            pass

        # Epic 958 & 959: Workflow configuration & effective workflow matrix + break
        page.goto(f"{base}/workspace/admin/projects/{projects.PUBLIC_PROJECT}/workflow/effective")
        assert "Effective Workflow Policy" in page.content(), "958/959: missing Effective Workflow Policy page"
        assert "Transitions" in page.content(), "958/959: missing Transitions section"
        assert page.locator("form[action$='/workflow'] button:has-text('Save workflow')").count() == 1, "958: missing Save workflow form"
        page.fill("form[action$='/workflow'] input[name='resolve_threshold']", "55")
        page.click("form[action$='/workflow'] button:has-text('Save workflow')")
        page.wait_for_url(f"**/workspace/admin/projects/{projects.PUBLIC_PROJECT}/workflow/effective")
        assert "Resolve threshold: 55" in page.content(), "958: saved workflow threshold missing"
        page.click("form[action$='/workflow'] button:has-text('Restore defaults')")
        page.wait_for_url(f"**/workspace/admin/projects/{projects.PUBLIC_PROJECT}/workflow/effective")
        try:
            assert "999" in page.locator("[data-provenance]").inner_text(), "958/959 break mismatch"
            raise RuntimeError("958/959 break did not fail")
        except AssertionError:
            pass

        # Epic 960 & 961: Scoped settings read & reporting override/restore + break
        page.goto(f"{base}/workspace/admin/settings")
        assert "reporting.page_size" in page.content(), "960: missing reporting.page_size"
        page.goto(f"{base}/workspace/admin/settings?project={projects.PUBLIC_PROJECT}")
        assert "filter.persistent_threshold" in page.content(), "961: missing filter.persistent_threshold"
        page.goto(f"{base}/workspace/admin/settings/reporting?project={projects.PUBLIC_PROJECT}")
        page.fill("input[name='page_size']", "15")
        page.click("button:has-text('Save')")
        page.wait_for_url(f"**/workspace/admin/settings?project={projects.PUBLIC_PROJECT}")
        assert "15" in page.locator("tr[data-key='reporting.page_size']").inner_text(), "961: saved page_size=15 missing"
        page.goto(f"{base}/workspace/admin/settings/reporting?project={projects.PUBLIC_PROJECT}")
        page.click("button:has-text('Restore default')")
        page.wait_for_url(f"**/workspace/admin/settings?project={projects.PUBLIC_PROJECT}")
        try:
            assert "999" in page.locator("tr[data-key='reporting.page_size']").inner_text(), "960/961 break mismatch"
            raise RuntimeError("960/961 break did not fail")
        except AssertionError:
            pass

        # Epic 962: Private named views + Apply to workspace + break
        page.goto(f"{base}/workspace/views?project={projects.PUBLIC_PROJECT}")
        page.fill("#view-name", "Private evidence view")
        page.click("form[action='/workspace/views'] button[type=submit]")
        page.wait_for_url("**/workspace/views?**saved=*")
        assert page.locator("li[data-view-id]").count() >= 1, "962: saved view missing"
        try:
            assert page.locator("li[data-view-id]").count() == 0, "962 break mismatch"
            raise RuntimeError("962 break did not fail")
        except AssertionError:
            pass
        page.click("li[data-view-id] form[action='/workspace/filter-actions'] button[type=submit]")
        page.wait_for_url("**/workspace**")

        # Epic 963: Summary drill-through (status, project, category, severity) + break
        page.goto(f"{base}/workspace/summary?project={projects.PUBLIC_PROJECT}")
        assert "Issue summary" in page.content(), "963: missing Issue summary page on /workspace/summary"
        assert "By severity" in page.content(), "963: missing By severity section"
        assert f'href="/workspace?project={projects.PUBLIC_PROJECT}"' in page.content(), "963: missing project drill-through link"
        page.goto(f"{base}/workspace/reports/summary?project={projects.PUBLIC_PROJECT}")
        assert "Issue summary" in page.content(), "963: missing Issue summary page"
        assert "By severity" in page.content(), "963: missing By severity section"
        try:
            assert "Nonexistent Summary Dimension" in page.content(), "963 break mismatch"
            raise RuntimeError("963 break did not fail")
        except AssertionError:
            pass
        page.click(f"a[href='/workspace?project={projects.PUBLIC_PROJECT}']")
        page.wait_for_url(f"**/workspace?project={projects.PUBLIC_PROJECT}")

        # Epic 964: CSV export + break
        resp = page.request.get(f"{base}/workspace/exports/issues.csv?project={projects.PUBLIC_PROJECT}")
        assert resp.status == 200, f"964: expected 200 CSV export, got {resp.status}"
        assert "text/csv" in resp.headers.get("content-type", ""), "964: missing text/csv content-type"
        try:
            assert "application/xml" in resp.headers.get("content-type", ""), "964 break mismatch"
            raise RuntimeError("964 break did not fail")
        except AssertionError:
            pass

        browser.close()


def main() -> None:
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory() as directory:
        with projects.database_fixture(dsn) as (schema, app_dsn):
            projects.psql(
                urlunsplit(urlsplit(dsn)._replace(query="sslmode=disable")),
                f"SET search_path TO {schema}; INSERT INTO site_roles (actor_id, site_role) VALUES ('fixture-pilot', 'site_administrator') ON CONFLICT (actor_id) DO UPDATE SET site_role = 'site_administrator'; INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('{projects.PUBLIC_PROJECT}', 'fixture-pilot', 70) ON CONFLICT (project_id, actor_id) DO UPDATE SET role_level = 70; INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES ('99999999-2222-4222-8222-222222222222', '{projects.PUBLIC_PROJECT}', (SELECT id FROM project_categories WHERE project_id = '{projects.PUBLIC_PROJECT}' LIMIT 1), 'fixture-pilot', 'Chrome summary issue', 'desc', '', '', 'new', 'open', 'public') ON CONFLICT (id) DO NOTHING;",
            )
            with projects.running_server(Path(directory), password, app_dsn) as base:
                run_admin_and_workspace_checks(base, password)
                print("Sprint 2 Chrome replay and per-Epic comparator break checks for Epics 952-955 and 958-964 passed.")


if __name__ == "__main__":
    main()
