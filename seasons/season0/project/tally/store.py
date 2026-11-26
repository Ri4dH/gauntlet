"""Load and save the JSON database."""

import json

from tally.errors import TallyError

SCHEMA_VERSION = 1


def empty():
    """Return a new, empty database."""
    return {"version": SCHEMA_VERSION, "expenses": [], "next_id": 1}


def load(path):
    """Load the database at path. A missing file is an empty database."""
    try:
        with open(path, encoding="utf-8") as f:
            data = json.load(f)
    except FileNotFoundError:
        return empty()
    except (OSError, ValueError) as exc:
        raise TallyError(f"cannot read database {path}: {exc}") from exc
    if not isinstance(data, dict):
        raise TallyError(f"cannot read database {path}: not a JSON object")
    data.setdefault("version", SCHEMA_VERSION)
    data.setdefault("expenses", [])
    data.setdefault("next_id", 1)
    return data


def save(path, data):
    """Write the database to path."""
    with open(path, "w", encoding="utf-8") as f:
        json.dump(data, f, ensure_ascii=False, indent=2)
        f.write("\n")
