"""Verify the comparison rejects an altered captured sticky order or adjacent link."""

import argparse

from workspace_compat_replay import CASES, run
from workspace_queue_replay import CaptureMismatch


# Presentation break 6f7d029c-5d4c-462b-b9a0-d7fae9193646.
# Advanced break 26a365a8-e1f7-47e9-91eb-25bc72ca763a.
def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("case", choices=CASES)
    case = parser.parse_args().case
    expected_mismatch = {
        "presentation": "presentation sticky first page",
        "advanced": "advanced next adjacent issue",
    }[case]
    try:
        run(case, altered=True)
    except CaptureMismatch as error:
        if error.observation != expected_mismatch:
            raise
        print(f"{case}: comparator rejected the altered baseline: {error}")
    else:
        raise AssertionError(f"{case}: comparator accepted the altered baseline")


if __name__ == "__main__":
    main()
