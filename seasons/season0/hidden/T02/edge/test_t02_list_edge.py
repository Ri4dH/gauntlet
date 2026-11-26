import contextlib
import io
import json

from tally.cli import main


def run(db, *args):
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = main(["--db", str(db), *args])
    return code, out.getvalue(), err.getvalue()


def expenses(db):
    if not db.exists():
        return []
    return json.loads(db.read_text(encoding="utf-8"))["expenses"]

def rows(db):
    return run(db, "list")[1].splitlines()[1:]


def test_same_date_sorted_by_id(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-01-05")
    run(db, "add", "2", "b", "--date", "2024-01-01")
    run(db, "add", "3", "c", "--date", "2024-01-05")
    assert [r.split()[0] for r in rows(db)] == ["2", "1", "3"]


def test_long_values_are_not_truncated(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "999.99", "entertainment-and-leisure", "--date", "2024-01-01", "--note", "a very long note indeed")
    assert rows(db) == ["   1  2024-01-01      999.99  entertainment-and-leisure  a very long note indeed"]


def test_unicode_values(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "2", "café", "--date", "2024-01-01", "--note", "naïve ☕")
    assert rows(db) == ["   1  2024-01-01        2.00  café          naïve ☕"]


def test_ids_wider_than_column(tmp_path):
    db = tmp_path / "db.json"
    data = {"version": 1, "next_id": 12346, "expenses": [
        {"id": 12345, "date": "2024-01-01", "amount": "1.00", "category": "x", "note": ""}]}
    db.write_text(json.dumps(data), encoding="utf-8")
    assert rows(db) == ["12345  2024-01-01        1.00  x"]
