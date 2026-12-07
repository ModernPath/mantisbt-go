"""Verify that the legacy queue comparator rejects an altered captured row."""

import argparse

from workspace_queue_replay import CaptureMismatch, ORDINARY, run


# UR-93-0 break 99d99d07-125f-45f0-a543-721d2464135d.
# SR-127-0 break bba22061-0c8a-45b0-9a6c-e384139aee94.
def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("case", choices=ORDINARY)
    case = parser.parse_args().case
    expected_mismatch = {
        "ordinary-ur": "ordinary second-page membership",
        "ordinary-sr": "ordinary first-page membership",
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
