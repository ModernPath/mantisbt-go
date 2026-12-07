"""Verify the deployed workspace queue, inspector and current project authorization."""

import os
from pathlib import Path
import secrets
import tempfile
from urllib.parse import parse_qs, urljoin, urlsplit

from playwright.sync_api import expect, sync_playwright

import projects


def issue(number):
    return f"94000000-0000-4000-8000-{number:012d}"


def queue_path(base, project=None, page=None, selected=None):
    query = []
    if selected:
        query.append("issue=" + issue(selected))
    if page is not None:
        query.append(f"page={page}")
    if project:
        query.append("project=" + project)
    return base + "/workspace" + ("?" + "&".join(query) if query else "")


def row_ids(page):
    return page.locator("#issue-queue tbody tr").evaluate_all(
        "(rows) => rows.map(row => row.getAttribute('data-issue-id'))"
    )


def sign_in(page, base, password):
    page.goto(base + "/workspace")
    expect(page).to_have_url(base + "/workspace/sign-in")
    page.get_by_label("Username").fill("pilot")
    page.get_by_label("Password").fill(password)
    page.get_by_role("button", name="Sign in").click()
    expect(page).to_have_url(base + "/workspace")


def seed(dsn, schema):
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        INSERT INTO project_categories (id, project_id, name, enabled)
        VALUES ('{issue(900)}', '{projects.PRIVATE_PROJECT}', 'Private controls', true);
        INSERT INTO issues
            (id, project_id, category_id, reporter_id, summary, description, steps,
             additional_information, status, resolution, visibility, created_at, updated_at, sticky)
        SELECT ('94000000-0000-4000-8000-' || lpad(i::text,12,'0'))::uuid,
               '{projects.PRIVATE_PROJECT}', '{issue(900)}', 'fixture-pilot',
               'Private fixture issue ' || i, 'Stored description ' || i, 'Stored steps ' || i,
               'Stored information ' || i, 'new','open','public',
               '2024-01-01'::timestamptz + i * INTERVAL '1 second',
               '2024-01-01'::timestamptz + i * INTERVAL '1 second', i=1
        FROM generate_series(1,21) AS fixture(i);
        INSERT INTO issues
            (id, project_id, category_id, reporter_id, summary, description, steps,
             additional_information, status, resolution, visibility, sticky)
        VALUES
            ('{issue(22)}','{projects.PUBLIC_PROJECT}','{projects.CATEGORY}','fixture-pilot',
             'Public fixture issue','Public stored text','','','in-progress','open','public',false),
            ('{issue(23)}','{projects.PRIVATE_PROJECT}','{issue(900)}','another-actor',
             'Unreadable sticky decoy','Unreadable text','','','new','open','private',true);
        INSERT INTO reporting_queue_settings (actor_id, project_id, columns, sticky_enabled, refresh_minutes)
        VALUES ('fixture-pilot', '{projects.PRIVATE_PROJECT}', ARRAY['id','summary','id','unsupported'], true, 10);
        """)


# UR-271-0 criterion 351c9d11-dae2-5418-949a-2bbba450a780; TestCase ee5440ae-6d6d-4555-827b-175cac780a38.
def verify(page, context, base, password, dsn, schema):
    sign_in(page, base, password)
    before_session = [item for item in context.cookies() if item["name"] == "__Host-mantis_session"]
    assert len(before_session) == 1
    private = projects.PRIVATE_PROJECT
    private_url = queue_path(base, private)
    public = projects.PUBLIC_PROJECT
    public_url = queue_path(base, public)
    page.goto(private_url)
    rows = row_ids(page)
    expected = [issue(1), *(issue(number) for number in range(21, 2, -1))]
    assert rows == expected, f"Scoped first page returned {rows}, expected {expected}"
    expect(page.locator("#issue-queue th")).to_have_text(["ID", "Summary"])
    expect(page.locator("#count-new")).to_have_text("21")
    expect(page.locator("#count-in-progress")).to_have_text("0")
    expect(page.locator("#queue-range")).to_have_text("1–20 of 21")
    expect(page.locator("body")).not_to_contain_text("Unreadable sticky decoy")
    item = page.get_by_role("link", name="Private fixture issue 21", exact=True)
    item.click()
    expect(page.locator("#issue-inspector h2")).to_have_text("Private fixture issue 21")
    expect(page.locator("#issue-inspector")).to_contain_text("Stored description 21")
    expect(page.locator('meta[http-equiv="refresh"]')).to_have_count(0)
    adjacent = page.get_by_role("link", name="Next issue", exact=True)
    adjacent.click()
    expect(page.locator("#issue-inspector h2")).to_have_text("Private fixture issue 20")
    page.reload()
    expect(page.locator("#issue-inspector h2")).to_have_text("Private fixture issue 20")
    page.go_back()
    expect(page.locator("#issue-inspector h2")).to_have_text("Private fixture issue 21")

    page.get_by_role("link", name="Next", exact=True).click()
    assert row_ids(page) == [issue(2)]
    expect(page.locator("#issue-inspector")).to_have_text("Select an issue.")
    expect(page.locator("#queue-range")).to_have_text("21–21 of 21")
    page_two = queue_path(base, private, 2)
    expect(page).to_have_url(page_two)
    refresh = page.locator('meta[http-equiv="refresh"]').get_attribute("content")
    seconds, url = refresh.split(";url=", 1)
    assert seconds == "600" and urljoin(base, url) == page_two
    page.goto(urljoin(base, url))
    assert row_ids(page) == [issue(2)]
    nav = [item for item in context.cookies() if item["name"] == "__Secure-mantis_issue_navigation"]
    assert len(nav) == 1 and nav[0]["secure"] and nav[0]["httpOnly"] and nav[0]["sameSite"] == "Lax"
    assert nav[0]["path"] == "/workspace" and issue(2) not in nav[0]["value"]
    page.get_by_role("link", name="Private fixture issue 2", exact=True).click()
    expect(page.locator("#issue-inspector h2")).to_have_text("Private fixture issue 2")
    expect(page.get_by_role("navigation", name="Adjacent issues").get_by_role("link")).to_have_count(0)

    page.get_by_role("link", name="Choose project", exact=True).click()
    with page.expect_response(base + f"/workspace/projects/{public}/select") as selection:
        page.get_by_role("link", name="Public Intake").click()
    assert selection.value.status == 303
    expect(page).to_have_url(public_url)
    expect(page.locator("#issue-inspector")).to_have_text("Select an issue.")
    assert row_ids(page) == [issue(22)]
    expect(page.locator("#queue-range")).to_have_text("1–1 of 1")
    expect(page.locator("#count-new")).to_have_text("0")
    expect(page.locator("#count-in-progress")).to_have_text("1")
    page.get_by_role("link", name="All Projects", exact=True).click()
    expect(page).to_have_url(base + "/workspace")
    assert issue(22) in row_ids(page) and issue(23) not in row_ids(page)
    expect(page.locator("#count-new")).to_have_text("21")
    expect(page.locator("#count-in-progress")).to_have_text("1")

    scoped_issue = queue_path(base, private, 2, 2)
    page.goto(scoped_issue)
    expect(page.locator("#issue-inspector h2")).to_have_text("Private fixture issue 2")
    page.goto(public_url)
    page.go_back()
    expect(page).to_have_url(scoped_issue)
    expect(page.locator("#issue-inspector h2")).to_have_text("Private fixture issue 2")
    page.goto(public_url)
    projects.psql(dsn, f"DELETE FROM {schema}.project_members WHERE project_id='{private}';")
    page.go_back()
    expect(page).to_have_url(scoped_issue)
    expect(page.locator("body")).to_have_text("Project unavailable.")
    active_session = [item for item in context.cookies() if item["name"] == "__Host-mantis_session"]
    assert active_session == before_session, "Project navigation modified the Identity cookie"

    page.goto(queue_path(base, public, selected=2))
    expect(page.locator("#issue-inspector")).to_have_text("Issue unavailable.")
    assert row_ids(page) == [issue(22)]
    for selector in ("page=%ZZ", "issue=%ZZ"):
        response = page.goto(public_url + "&" + selector)
        if selector.startswith("page"):
            assert response.status == 400
            assert response.text() == "Invalid queue page.\n"
        else:
            assert response.status == 200
            expect(page.locator("#issue-inspector")).to_have_text("Issue unavailable.")
            assert row_ids(page) == [issue(22)]
    assert parse_qs(urlsplit(page.url).query)["project"] == [public]


def seed_redirect(dsn, schema):
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        INSERT INTO issues
            (id, project_id, category_id, reporter_id, summary, description, steps,
             additional_information, status, resolution, visibility, created_at, updated_at, sticky)
        SELECT ('94000000-0000-4000-8000-' || lpad(i::text,12,'0'))::uuid,
            '{projects.PUBLIC_PROJECT}', '{projects.CATEGORY}',
            CASE WHEN i<=20 THEN 'fixture-pilot' ELSE 'other-actor' END,
            'Older sticky issue ' || i, 'Stored description', '', '', 'new', 'open',
            CASE WHEN i<=20 THEN 'public' ELSE 'private' END,
            '2024-01-01'::timestamptz + i*INTERVAL '1 second',
            '2024-01-01'::timestamptz + i*INTERVAL '1 second', true
        FROM generate_series(1,21) AS fixture(i);
        INSERT INTO reporting_queue_settings (actor_id, project_id, sticky_enabled)
        VALUES ('fixture-pilot', '{projects.PUBLIC_PROJECT}', true);
        """)


# UR-271-0 criterion 351c9d11-dae2-5418-949a-2bbba450a780; TestCase ee5440ae-6d6d-4555-827b-175cac780a38.
def verify_report_redirect(page, _context, base, password, dsn, schema):
    sign_in(page, base, password)
    project = projects.PUBLIC_PROJECT
    scope = queue_path(base, project)
    page.goto(scope)
    sticky_ids = [issue(number) for number in range(20, 0, -1)]
    assert row_ids(page) == sticky_ids
    page.get_by_role("link", name="Report issue", exact=True).click()
    summary = "New report <fixture> " + "x" * (128 - len("New report <fixture> "))
    description = "Browser report stored through the normal form."
    page.get_by_label("Summary").fill(summary)
    page.get_by_label("Category").select_option(projects.CATEGORY)
    page.get_by_label("Description").fill(description)
    page.get_by_label("Steps to reproduce").fill("Open the workspace.")
    page.get_by_label("Additional information").fill("Expected on page two.")
    with page.expect_response(base + "/workspace/issues") as submission:
        page.get_by_role("button", name="Submit issue").click()
    response = submission.value
    assert response.status == 303
    location = urljoin(base, response.headers["location"])
    selector = parse_qs(urlsplit(location).query)
    assert set(selector) == {"project", "issue"} and selector["project"] == [project]
    reported = selector["issue"][0]
    expect(page).to_have_url(location)
    assert row_ids(page) == [reported], "938 redirect did not select the page with the new unsticky report"
    expect(page.locator("#issue-queue tbody")).to_contain_text(summary)
    expect(page.locator("#issue-inspector h2")).to_have_text(summary)
    expect(page.locator("#issue-inspector")).to_contain_text(description)
    expect(page.locator("#issue-inspector")).to_contain_text("Open the workspace.")
    expect(page.locator("#issue-inspector")).to_contain_text("Expected on page two.")
    expect(page.locator("#count-new")).to_have_text("21")
    expect(page.locator("#queue-range")).to_have_text("21–21 of 21")
    expect(page.get_by_role("link", name="Previous", exact=True)).to_be_visible()
    expect(page.get_by_role("link", name="Next", exact=True)).to_have_count(0)
    stored = projects.psql(dsn, f"""
        SELECT i.id, i.sticky, i.description, h.event_type
        FROM {schema}.issues i JOIN {schema}.issue_history h ON i.id=h.issue_id
        WHERE i.id='{reported}';
        """)
    assert stored == f"{reported}|f|{description}|issue_created", stored

    page.goto(scope)
    assert row_ids(page) == sticky_ids
    page.go_back()
    expect(page).to_have_url(location)
    assert row_ids(page) == [reported]
    expect(page.locator("#issue-inspector h2")).to_have_text(summary)
    page.goto(location + "&page=1")
    assert row_ids(page) == sticky_ids
    expect(page.locator("#issue-inspector h2")).to_have_text(summary)
    page.goto(queue_path(base, project, selected=21))
    assert row_ids(page) == sticky_ids
    expect(page.locator("#issue-inspector")).to_have_text("Issue unavailable.")
    projects.psql(dsn, f"UPDATE {schema}.reporting_queue_settings SET sticky_enabled=false;")
    page.goto(scope)
    assert row_ids(page) == [reported, *sticky_ids[:-1]]
    expect(page.locator("#count-new")).to_have_text("21")


def verify_filter_count(page, _context, base, password, _dsn, _schema):
    sign_in(page, base, password)
    project = projects.PUBLIC_PROJECT
    scope = queue_path(base, project)
    expected = [issue(number) for number in range(801, 809)]
    page.goto(scope)
    page.locator('form[aria-label="Filter issues"] select[name="status"]').select_option("new")
    page.get_by_role("button", name="Apply filters", exact=True).click()
    expect(page.locator("#queue-range")).to_have_text("1–8 of 8")
    assert row_ids(page) == expected
    for status in ("new", "in-progress", "resolved"):
        expect(page.locator(f"#count-{status}")).to_have_text("8")
    expect(page.get_by_role("link", name="Next", exact=True)).to_have_count(0)

    search = f"{base}/workspace/search?project={project}&status=10"
    with page.expect_response(search) as redirect:
        response = page.goto(search)
    assert redirect.value.status == 303 and response.status == 200
    view = parse_qs(urlsplit(page.url).query)
    assert view["project"] == [project] and view["view"] == ["temporary"] and view["filter"]
    assert row_ids(page) == expected
    expect(page.locator("#queue-range")).to_have_text("1–8 of 8")
    for status in ("new", "in-progress", "resolved"):
        expect(page.locator(f"#count-{status}")).to_have_text("8")
    expect(page.get_by_role("link", name="Next", exact=True)).to_have_count(0)


def run_browser(dsn, fixture, verify_case):
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory(prefix="mantis-queue-browser-") as directory:
        with projects.database_fixture(dsn) as (schema, app_dsn):
            fixture(dsn, schema)
            # A disposable checkout of the pre-queue application can use the same seeded schema.
            alternate = os.environ.get("MANTIS_QUEUE_BROWSER_TARGET")
            if alternate:
                projects.TARGET = Path(alternate)
            with projects.running_server(Path(directory), password, app_dsn) as base:
                with sync_playwright() as runtime:
                    browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
                    try:
                        context = browser.new_context(ignore_https_errors=True)
                        verify_case(context.new_page(), context, base, password, dsn, schema)
                    finally:
                        browser.close()

def main():
    dsn = projects.fixture_connection()
    run_browser(dsn, seed, verify)
    run_browser(dsn, seed_redirect, verify_report_redirect)
    if os.environ.get("MANTIS_PILOT_QUEUE_FILTER_INTEGRATED") == "1":
        from workspace_queue_replay import seed_ordinary

        run_browser(dsn, seed_ordinary, verify_filter_count)
    print("Workspace queue, inspector, scoped counts, refresh and report redirect passed.")


if __name__ == "__main__":
    main()
