"""Replay and break checks for UR-285-0 (Private saved views)."""

import argparse
from playwright.sync_api import sync_playwright

from workspace_queue import sign_in

# TestCases:
#   Replay: e3f47308-d505-4784-8669-3ba63b63323b
#   Break:  8e3e95ea-448f-4369-a3c4-c176645a2d40


def run_replay(base_url: str, project_id: str, username: str, password: str, break_owner: bool = False) -> None:
    with sync_playwright() as p:
        browser = p.chromium.launch()
        context = browser.new_context(ignore_https_errors=True)
        page = context.new_page()
        sign_in(page, base_url, username, password)

        page.goto(f"{base_url}/workspace/views?project={project_id}")
        page.fill("#view-name", "Private evidence view")
        page.click("form[action='/workspace/views'] button[type=submit]")
        page.wait_for_url("**/workspace/views?**saved=*")

        items = page.locator("li[data-view-id]")
        assert items.count() >= 1, "saved private view missing from list"
        if break_owner:
            assert items.count() == 0, "deliberate break check: expected 0 views"

        page.click("li[data-view-id] form[action='/workspace/filter-actions'] button[type=submit]")
        page.wait_for_url("**/workspace**")
        browser.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--base", required=True)
    parser.add_argument("--project", required=True)
    parser.add_argument("--username", required=True)
    parser.add_argument("--password", required=True)
    parser.add_argument("--break-owner", action="store_true")
    args = parser.parse_args()
    run_replay(args.base, args.project, args.username, args.password, args.break_owner)
