"""Verify that the API token comparator rejects an altered captured field (EC-7)."""

import argparse

from api_tokens_replay import CaptureMismatch, run


ALTERATIONS = {
    "unused-label": (("listing", "unused_label"), "Never Used"),
    "revoke-status": (("revocation", "rest_current"), 200),
    "owner-only": (("listing", "owner_metadata_only"), False),
}


# UR-289-0 c:3fc52b9b, UR-290-0 c:2fc6e228, SR-349-0 c:416c1ae4 c:baf6430b
# Compared replay break TestCase dee717d9-d545-4c5a-abee-bb452a9a1cd2
def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("case", choices=ALTERATIONS, nargs="?", default="unused-label")
    case = parser.parse_args().case
    path, value = ALTERATIONS[case]
    expected = ".".join(path)
    try:
        run(altered=(path, value))
    except CaptureMismatch as error:
        if error.observation != expected:
            raise
        print(f"{case}: comparator rejected the altered field {expected}: {error}")
    else:
        raise AssertionError(f"{case}: comparator accepted the altered field {expected}")


if __name__ == "__main__":
    main()
