"""Drive the deployed compatibility filter forms through real Chrome navigation."""

import json
import os
from pathlib import Path
import re
import secrets
import tempfile
from urllib.parse import parse_qs, urlencode, urljoin, urlsplit

from playwright.sync_api import expect, sync_playwright

import projects


def issue(number):
    return f"94100000-0000-4000-8000-{number:012d}"


def seed(dsn, schema):
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        GRANT INSERT (actor_id,scope,filter), UPDATE (filter)
            ON workspace_working_filters TO {schema}_app;
        INSERT INTO project_actor_roles (actor_id, role_level) VALUES ('fixture-pilot', 70);
        INSERT INTO project_categories (id, project_id, name, enabled)
        VALUES ('{issue(10)}','{projects.PUBLIC_PROJECT}','Mechanical',true);
        INSERT INTO issues
            (id, project_id, category_id, reporter_id, summary, description, steps,
             additional_information, status, resolution, visibility, created_at, updated_at, severity)
        VALUES
            ('{issue(1)}','{projects.PUBLIC_PROJECT}','{projects.CATEGORY}','fixture-pilot',
             'Quartz new issue','Fixture description','','','new','open','public','2024-01-03','2024-01-03',50),
            ('{issue(2)}','{projects.PUBLIC_PROJECT}','{projects.CATEGORY}','fixture-pilot',
             'Quartz resolved issue','Fixture description','','','resolved','open','public','2024-01-02','2024-01-02',50),
            ('{issue(3)}','{projects.PUBLIC_PROJECT}','{projects.CATEGORY}','fixture-pilot',
             'Granite assigned issue','Fixture description','','','in-progress','open','public','2024-01-01','2024-01-01',50),
            ('{issue(4)}','{projects.PUBLIC_PROJECT}','{projects.CATEGORY}','another-actor',
             'Quartz private issue','Fixture description','','','new','open','private','2024-01-04','2024-01-04',50),
            ('{issue(5)}','{projects.PUBLIC_PROJECT}','{issue(10)}','fixture-pilot',
             'Quartz mechanical issue','Fixture description','','','resolved','open','public','2024-01-05','2024-01-05',50),
            ('{issue(6)}','{projects.PUBLIC_PROJECT}','{projects.CATEGORY}','fixture-pilot',
             'Quartz major issue','Fixture description','','','resolved','open','public','2024-01-06','2024-01-06',60);
        INSERT INTO issue_tags VALUES (94121,'fixture-red'),(94122,'fixture-blue');
        INSERT INTO issue_tag_links VALUES ('{issue(1)}',94121),('{issue(2)}',94121),
            ('{issue(2)}',94122),('{issue(3)}',94122);
        UPDATE projects SET is_public=false WHERE id='{projects.PUBLIC_PROJECT}';
        INSERT INTO project_members (project_id, actor_id, role_level)
        VALUES ('{projects.PUBLIC_PROJECT}', 'fixture-pilot', 25);
        INSERT INTO workspace_filter_policies (scope, summary_threshold)
        VALUES ('{projects.PUBLIC_PROJECT}', 25);
        """)


def sign_in(page, base, password):
    page.goto(base + "/workspace")
    expect(page).to_have_url(base + "/workspace/sign-in")
    page.get_by_label("Username").fill("pilot")
    page.get_by_label("Password").fill(password)
    page.get_by_role("button", name="Sign in").click()
    expect(page).to_have_url(base + "/workspace")


def expect_rows(page, *expected):
    rows = page.locator("tr[data-issue-id]").evaluate_all("(rows) => rows.map(row => row.dataset.issueId)")
    assert rows == [issue(i) for i in expected], rows


def keyed(page, base, path):
    current = urlsplit(page.url)
    assert current.netloc == urlsplit(base).netloc and current.path == path, page.url
    query = parse_qs(current.query)
    assert set(query) == {"filter", "project", "view"}
    assert query["project"] == [projects.PUBLIC_PROJECT] and query["view"] == ["temporary"]
    key, = query["filter"]
    assert re.fullmatch(r"[A-Za-z0-9_-]{43}", key)
    return key


def working(dsn, schema):
    payload = projects.psql(dsn, f"SELECT filter::text FROM {schema}.workspace_working_filters;")
    return json.loads(payload) if payload else None


# Ordinary filter browser criterion 5fbc18b6-ffa4-5ddb-8a1e-26fa782104df,
# TestCase aef1e254-7f94-4a57-a9df-15ce37e8cf6d.
def exercise_ordinary(page, scope):
    controls = page.get_by_role("form", name="Filter issues", exact=True)
    controls.get_by_label("Search", exact=True).fill("Quartz")
    controls.locator('select[name="status"]').select_option("new")
    controls.get_by_role("button", name="Apply filters", exact=True).click()
    selector = parse_qs(urlsplit(page.url).query)
    assert selector == {"project": [projects.PUBLIC_PROJECT], "q": ["Quartz"], "status": ["new"]}
    expect_rows(page, 1)
    page.get_by_role("link", name="Quartz new issue", exact=True).click()
    selected = page.url
    page.reload()
    expect(page.locator("#issue-inspector h2")).to_have_text("Quartz new issue")
    controls.get_by_role("link", name="Reset filters", exact=True).click()
    expect(page).to_have_url(scope)
    expect_rows(page, 6, 5, 1, 2, 3)
    expect(page.locator("#issue-inspector")).to_have_text("Select an issue.")
    page.go_back()
    expect(page).to_have_url(selected)
    expect(page.locator("#issue-inspector h2")).to_have_text("Quartz new issue")
    expect_rows(page, 1)
    expect(controls.get_by_label("Search", exact=True)).to_have_value("Quartz")
    expect(controls.locator('select[name="status"]')).to_have_value("new")


# UR-94-0 and UR-95-0: top-level temporary navigation and signed working controls.
def exercise(page, context, base, password, dsn, schema):
    sign_in(page, base, password)
    scope = f"{base}/workspace?project={projects.PUBLIC_PROJECT}"
    search = f"{base}/workspace/search"
    action = f"{base}/workspace/filter-actions"
    identity, = [cookie["value"] for cookie in context.cookies() if cookie["name"] == "__Host-mantis_session"]
    page.goto(scope)
    assert page.locator('form[action="/workspace/search"]').count() == 1, (
        "The native temporary search form is missing from the workspace"
    )
    exercise_ordinary(page, scope)
    tag_query = urlencode({"project": projects.PUBLIC_PROJECT, "tag_string": "+fixture-red;+fixture-blue"})
    page.goto(search + "?" + tag_query)
    keyed(page, base, "/workspace")
    expect_rows(page, 2)
    assert working(dsn, schema) is None
    page.goto(scope)
    page.get_by_text("Temporary search", exact=True).click()
    temporary = page.get_by_role("form", name="Temporary search", exact=True)
    temporary.get_by_label("Search", exact=True).fill("Quartz")
    temporary.locator('select[name="status"]').select_option("10")
    with page.expect_response(lambda response: response.url.startswith(search + "?")) as temporary_response:
        temporary.get_by_role("button", name="Search temporarily", exact=True).click()
    assert temporary_response.value.status == 303
    existing = page.url
    old_key = keyed(page, base, "/workspace")
    expect_rows(page, 1)
    assert identity not in page.content() and working(dsn, schema) is None

    merge = page.get_by_role("form", name="Update filter", exact=True)
    merge.get_by_label("Search", exact=True).fill("Granite")
    merge.locator('select[name="status"]').select_option("50")
    merge.get_by_label("Temporary filter", exact=True).check()
    merge.get_by_label("Create a new filter link", exact=True).check()
    with page.expect_response(action) as merged:
        merge.get_by_role("button", name="Update filter", exact=True).click()
    assert merged.value.status == 303
    assert keyed(page, base, "/workspace") != old_key
    expect_rows(page, 3)
    assert working(dsn, schema) is None
    page.goto(existing)
    assert keyed(page, base, "/workspace") == old_key
    expect_rows(page, 1)

    page.goto(scope)
    page.get_by_text("Temporary search", exact=True).click()
    temporary = page.get_by_role("form", name="Temporary search", exact=True)
    temporary.get_by_label("Search", exact=True).fill("Quartz")
    temporary.get_by_text("More filters", exact=True).click()
    temporary.get_by_label("Category", exact=True).fill("General")
    temporary.locator('select[name="severity"]').select_option("50")
    temporary.locator('select[name="sort"]').select_option("date_submitted")
    temporary.locator('select[name="dir"]').select_option("ASC")
    with page.expect_response(lambda response: response.url.startswith(search + "?")) as print_redirect:
        temporary.get_by_role("button", name="Search and print", exact=True).click()
    assert print_redirect.value.status == 303
    keyed(page, base, "/workspace/print")
    expect_rows(page, 2, 1)
    assert working(dsn, schema) is None

    page.goto(scope)
    page.get_by_role("link", name="Working filters", exact=True).click()
    fresh = page.get_by_role("form", name="Apply new filter", exact=True)
    fresh.get_by_label("Search", exact=True).fill("Quartz")
    fresh.locator('select[name="status"]').select_option("10")
    fresh.locator('select[name="destination"]').select_option("print")
    fresh.get_by_label("Working filter", exact=True).check()
    with page.expect_response(action) as persisted:
        fresh.get_by_role("button", name="Apply new filter", exact=True).click()
    assert persisted.value.status == 303
    print_key = keyed(page, base, "/workspace/print")
    expect_rows(page, 1)
    record = working(dsn, schema)
    assert record["Search"] == "Quartz" and record["Numbers"]["status"] == [10]
    page.get_by_role("link", name="Back to workspace", exact=True).click()
    assert keyed(page, base, "/workspace") == print_key
    expect_rows(page, 1)

    merge = page.get_by_role("form", name="Update filter", exact=True)
    merge.get_by_label("Search", exact=True).fill("Granite")
    merge.locator('select[name="status"]').select_option("50")
    with page.expect_response(action) as persisted_again:
        merge.get_by_role("button", name="Update filter", exact=True).click()
    assert persisted_again.value.status == 303
    assert keyed(page, base, "/workspace") != print_key
    expect_rows(page, 3)
    record = working(dsn, schema)
    assert record["Search"] == "Granite" and record["Numbers"]["status"] == [50]
    assert identity not in page.content()
    page.goto(urljoin(base, persisted.value.headers["location"]))
    expect_rows(page, 1)

    page.goto(scope)
    page.get_by_role("link", name="Working filters", exact=True).click()
    generalize = page.get_by_role("form", name="Generalize filter", exact=True)
    generalize.locator('select[name="destination"]').select_option("summary")
    with page.expect_response(action) as summary:
        generalize.get_by_role("button", name="Generalize filter", exact=True).click()
    assert summary.value.status == 303
    expect(page).to_have_url(f"{base}/workspace/summary?project={projects.PUBLIC_PROJECT}")
    expect(page.locator('[data-summary-status="new"]')).to_have_text("1")
    assert working(dsn, schema)["Search"] == "Granite"


def main():
    os.environ["MANTIS_PILOT_COMPAT_TAG_SEPARATOR"] = ";"
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory(prefix="mantis-compatibility-browser-") as directory:
        with projects.database_fixture(dsn) as (schema, app_dsn):
            seed(dsn, schema)
            with projects.running_server(Path(directory), password, app_dsn) as base:
                with sync_playwright() as runtime:
                    browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
                    try:
                        context = browser.new_context(ignore_https_errors=True)
                        exercise(context.new_page(), context, base, password, dsn, schema)
                    finally:
                        browser.close()
    print("Native temporary browse/print and signed working filter controls passed.")


if __name__ == "__main__":
    main()
