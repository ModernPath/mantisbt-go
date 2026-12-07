"""Replay and break checks for UR-284-0 (Project administration index and settings)."""

import argparse
from pathlib import Path
from playwright.sync_api import sync_playwright

import projects
from workspace_queue import sign_in

# TestCases:
#   Replay: 9153918c-7f5f-4f7a-b954-2d3a202c0140
#   Break:  21958575-4d97-4880-8d9c-84a37ea3d3bd

LEGACY_IDS = {
    810: "81000000-0000-4000-8000-000000000810",
    811: "81100000-0000-4000-8000-000000000811",
    812: "81200000-0000-4000-8000-000000000812",
    813: "81300000-0000-4000-8000-000000000813",
    814: "81400000-0000-4000-8000-000000000814",
    816: "81600000-0000-4000-8000-000000000816",
    819: "81900000-0000-4000-8000-000000000819",
}

EXPECTED_DEFAULT_SEQUENCE = [
    (LEGACY_IDS[810], 0),
    (LEGACY_IDS[812], 1),
    (LEGACY_IDS[813], 1),
    (LEGACY_IDS[814], 2),
    (LEGACY_IDS[816], 0),
    (LEGACY_IDS[819], 0),
    (LEGACY_IDS[811], 0),
]


def run_replay(base_url: str, username: str, password: str, break_depth: bool = False) -> None:
    with sync_playwright() as p:
        browser = p.chromium.launch()
        context = browser.new_context(ignore_https_errors=True)
        page = context.new_page()
        sign_in(page, base_url, username, password)

        page.goto(f"{base_url}/workspace/admin/projects")
        page.wait_for_url("**/workspace/admin/confirm")
        page.fill("#password", password)
        page.click("button[type=submit]")
        page.wait_for_url("**/workspace/admin/projects")

        rows = page.locator("tbody tr[data-project-id]")
        actual = [
            (rows.nth(i).get_attribute("data-project-id"), int(rows.nth(i).get_attribute("data-depth")))
            for i in range(rows.count())
        ]
        expected = list(EXPECTED_DEFAULT_SEQUENCE)
        if break_depth:
            expected[5] = (LEGACY_IDS[819], 1)
        assert actual == expected, f"hierarchy mismatch: actual={actual} expected={expected}"

        page.click(f"a[href='/workspace/admin/projects/{LEGACY_IDS[810]}']")
        page.wait_for_url(f"**/workspace/admin/projects/{LEGACY_IDS[810]}")
        browser.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--base", required=True)
    parser.add_argument("--username", required=True)
    parser.add_argument("--password", required=True)
    parser.add_argument("--break-depth", action="store_true")
    args = parser.parse_args()
    run_replay(args.base, args.username, args.password, args.break_depth)
