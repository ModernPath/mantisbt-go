"""Replay the captured compatibility paging, refresh, scope and adjacent issue links."""

import argparse
import os
from pathlib import Path
import secrets
import tempfile
from urllib.parse import parse_qs, urlencode, urljoin, urlsplit

from playwright.sync_api import expect, sync_playwright

import projects
from workspace_queue import issue, row_ids, sign_in
from workspace_queue_replay import equal


CASES = ("presentation", "advanced")
PRIMARY = projects.PUBLIC_PROJECT
OTHER = projects.PRIVATE_PROJECT
HIDDEN = issue(904)


def url(base, project="", page=None, selected=None, view="working"):
    fields = {}
    if selected:
        fields["issue"] = issue(selected)
    if page is not None:
        fields["page"] = page
    if project:
        fields["project"] = project
    if view:
        fields["view"] = view
    return base + "/workspace" + ("?" + urlencode(fields) if fields else "")


def seed(dsn, schema):
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        INSERT INTO projects (id, name, enabled, is_public)
        VALUES ('{HIDDEN}', 'Unavailable Intake', true, false);
        INSERT INTO project_categories (id, project_id, name, enabled)
        VALUES ('{issue(900)}', '{OTHER}', 'Other category', true),
               ('{issue(901)}', '{HIDDEN}', 'Unavailable category', true);
        INSERT INTO project_actor_roles (actor_id, role_level) VALUES ('fixture-pilot', 25);
        INSERT INTO issues
            (id, project_id, category_id, reporter_id, summary, description, steps,
             additional_information, status, resolution, visibility, created_at, updated_at, sticky)
        SELECT ('94000000-0000-4000-8000-' || lpad(i::text,12,'0'))::uuid,
            project_id, category_id, reporter, 'Captured issue ' || i, 'Stored description ' || i, '', '',
            status, 'open', visibility, '2024-01-01'::timestamptz + offset_seconds * INTERVAL '1 second',
            '2024-01-01'::timestamptz + offset_seconds * INTERVAL '1 second', sticky
        FROM (VALUES
            (701,'{PRIMARY}'::uuid,'{projects.CATEGORY}'::uuid,'fixture-pilot','new','public',6,false),
            (702,'{PRIMARY}'::uuid,'{projects.CATEGORY}'::uuid,'fixture-pilot','in-progress','public',5,false),
            (703,'{PRIMARY}'::uuid,'{projects.CATEGORY}'::uuid,'fixture-pilot','in-progress','private',4,true),
            (704,'{PRIMARY}'::uuid,'{projects.CATEGORY}'::uuid,'another-actor','new','private',3,true),
            (705,'{OTHER}'::uuid,'{issue(900)}'::uuid,'fixture-pilot','new','public',2,false),
            (706,'{HIDDEN}'::uuid,'{issue(901)}'::uuid,'fixture-pilot','new','public',1,false)
        ) AS fixture(i, project_id, category_id, reporter, status, visibility, offset_seconds, sticky);
        INSERT INTO reporting_queue_settings (actor_id, project_id, columns, sticky_enabled, refresh_minutes)
        VALUES ('fixture-pilot','{PRIMARY}',ARRAY['id','summary'],true,10);
        """)


# Capture ff868129-6a49-433e-846e-ed429ed4e4d9 replay b679179e-48c2-4358-8c8b-1e2d1547e4e8.
def presentation(page, context, base, dsn, schema, altered):
    path = url(base, PRIMARY)
    response = page.goto(path)
    equal("presentation response", response.status, 200)
    equal("presentation sticky first page", row_ids(page), [issue(701 if altered else 703), issue(701)])
    equal("presentation columns", page.locator("#issue-queue th").all_text_contents(), ["ID", "Summary"])
    page.get_by_role("link", name="Next", exact=True).click()
    equal("presentation page two", row_ids(page), [issue(702)])
    refresh = page.locator('meta[http-equiv="refresh"]').get_attribute("content")
    seconds, destination = refresh.split(";url=", 1)
    equal("presentation refresh seconds", seconds, "600")
    equal("presentation refresh path", urljoin(base, destination), url(base, PRIMARY, 2))
    page.goto(urljoin(base, destination))
    equal("presentation refreshed membership", row_ids(page), [issue(702)])
    navigation = [
        cookie for cookie in context.cookies()
        if cookie["name"] == "__Secure-mantis_issue_navigation"
    ]
    equal("presentation navigation cookie count", len(navigation), 1)
    cookie = navigation[0]
    equal("presentation cookie path and flags",
          (cookie["path"], cookie["secure"], cookie["httpOnly"], cookie["sameSite"]),
          ("/workspace", True, True, "Lax"))
    assert issue(702) not in cookie["value"]
    page.get_by_role("link", name="Captured issue 702", exact=True).click()
    expect(page.locator("#issue-inspector h2")).to_have_text("Captured issue 702")
    equal("presentation singleton adjacent links",
          page.get_by_role("navigation", name="Adjacent issues").get_by_role("link").count(), 0)
    equal("presentation inspector refresh count", page.locator('meta[http-equiv="refresh"]').count(), 0)
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        UPDATE reporting_queue_settings SET refresh_minutes=0;
        INSERT INTO workspace_working_filters (actor_id, scope, filter)
        VALUES ('fixture-pilot', '{PRIMARY}', '{{"Version":0}}'::jsonb);
        """)
    obsolete = page.goto(path)
    equal("presentation obsolete working response", obsolete.status, 200)
    equal("presentation obsolete preserves requested URL", page.url, path)
    equal("presentation obsolete default membership", row_ids(page), [issue(703), issue(701)])
    equal("presentation refresh disabled", page.locator('meta[http-equiv="refresh"]').count(), 0)
    payload = projects.psql(dsn, f"SELECT filter::text FROM {schema}.workspace_working_filters;")
    equal("presentation obsolete payload unchanged", payload, '{"Version": 0}')


# Capture 97460475-f5f7-4fba-bcf7-908625e956d5 replay d4f2c7fd-ed2c-45f3-b41d-430315455e07.
def advanced(page, _context, base, dsn, schema, altered):
    path = url(base, PRIMARY)
    page.goto(path)
    equal("advanced scoped first page", row_ids(page), [issue(703), issue(701)])
    page.get_by_role("link", name="Captured issue 703", exact=True).click()
    expect(page.locator("#issue-inspector h2")).to_have_text("Captured issue 703")
    next_link = page.get_by_role("link", name="Next issue", exact=True)
    equal("advanced next adjacent issue", urljoin(base, next_link.get_attribute("href")),
          url(base, PRIMARY, selected=702 if altered else 701))
    next_link.click()
    expect(page.locator("#issue-inspector h2")).to_have_text("Captured issue 701")
    prev_link = page.get_by_role("link", name="Previous issue", exact=True)
    equal("advanced previous adjacent issue", urljoin(base, prev_link.get_attribute("href")),
          url(base, PRIMARY, selected=703))
    prev_link.click()
    expect(page.locator("#issue-inspector h2")).to_have_text("Captured issue 703")

    page.get_by_role("link", name="Next", exact=True).click()
    equal("advanced second page", row_ids(page), [issue(702)])
    page.get_by_role("link", name="Captured issue 702", exact=True).click()
    expect(page.locator("#issue-inspector h2")).to_have_text("Captured issue 702")
    equal("advanced singleton adjacent links",
          page.get_by_role("navigation", name="Adjacent issues").get_by_role("link").count(), 0)
    page.goto(url(base, PRIMARY, 2, 701))
    expect(page.locator("#issue-inspector h2")).to_have_text("Captured issue 701")
    equal("advanced off-page adjacent links",
          page.get_by_role("navigation", name="Adjacent issues").get_by_role("link").count(), 0)

    page.get_by_role("link", name="Choose project", exact=True).click()
    choice = page.get_by_role("link", name="Private Intake")
    selection = base + f"/workspace/projects/{OTHER}/select-filter-scope?" + urlencode({"project": PRIMARY, "view": "working"})
    equal("advanced picker preserves prior working scope", urljoin(base, choice.get_attribute("href")), selection)
    with page.expect_response(selection) as changed:
        choice.click()
    equal("advanced target project redirect status", changed.value.status, 303)
    equal("advanced target project redirect path", urljoin(base, changed.value.headers["location"]),
          url(base, OTHER))
    expect(page).to_have_url(url(base, OTHER))
    equal("advanced other project membership", row_ids(page), [issue(705)])
    equal("advanced other project interval", page.locator("#queue-range").inner_text(), "1–1 of 1")
    page.get_by_role("link", name="All Projects", exact=True).click()
    response = page.goto(url(base))
    equal("advanced all-project response", response.status, 200)
    equal("advanced all-project first page", row_ids(page), [issue(703), issue(701)])
    page.get_by_role("link", name="Next", exact=True).click()
    equal("advanced all-project second page", row_ids(page), [issue(702), issue(705)])
    for denied in (704, 706):
        page.goto(url(base, selected=denied))
        expect(page.locator("#issue-inspector")).to_have_text("Issue unavailable.")
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        UPDATE issues SET sticky=false;
        UPDATE issues SET updated_at='2024-02-01' WHERE id='{issue(702)}';
        """)
    page.goto(url(base, PRIMARY))
    equal("advanced default update ordering", row_ids(page), [issue(702), issue(701)])
    page.goto(url(base, PRIMARY, 99))
    equal("advanced clamped ordering", row_ids(page), [issue(703)])
    expected_page = parse_qs(urlsplit(page.locator('a[rel="prev"]').get_attribute("href")).query)
    equal("advanced clamped previous target", expected_page, {"page": ["1"], "project": [PRIMARY], "view": ["working"]})


def run(mode, altered=False):
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    os.environ["MANTIS_PILOT_COMPAT_PAGE_SIZE"] = "2"
    os.environ["MANTIS_PILOT_COMPAT_STICKY"] = "true"
    compare = {"presentation": presentation, "advanced": advanced}[mode]
    with tempfile.TemporaryDirectory(prefix="mantis-compat-replay-") as directory:
        with projects.database_fixture(dsn) as (schema, app_dsn):
            seed(dsn, schema)
            with projects.running_server(Path(directory), password, app_dsn) as base:
                with sync_playwright() as runtime:
                    browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
                    try:
                        context = browser.new_context(ignore_https_errors=True)
                        page = context.new_page()
                        sign_in(page, base, password)
                        compare(page, context, base, dsn, schema, altered)
                    finally:
                        browser.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("case", choices=CASES)
    case = parser.parse_args().case
    run(case)
    print(f"{case}: target matched the captured compatibility queue")


if __name__ == "__main__":
    main()
