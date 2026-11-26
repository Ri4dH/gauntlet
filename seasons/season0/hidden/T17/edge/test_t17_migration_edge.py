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


def write(db, doc):
    db.write_text(json.dumps(doc), encoding="utf-8")


def test_string_ids_sort_numerically(tmp_path):
    db = tmp_path / "db.json"
    write(db, {"version": 1, "next_id": "11", "expenses": [
        {"id": "10", "date": "2024-03-01", "amount": "1.00", "category": "a", "note": ""},
        {"id": "9", "date": "2024-03-01", "amount": "1.00", "category": "a", "note": ""}]})
    rows = run(db, "list")[1].splitlines()[1:]
    assert [r.split()[0] for r in rows] == ["9", "10"]
    assert run(db, "add", "1", "a", "--date", "2024-03-01")[1] == "Added #11\n"


def test_empty_tag_string(tmp_path):
    db = tmp_path / "db.json"
    write(db, {"version": 1, "next_id": 2, "expenses": [
        {"id": 1, "date": "2024-03-01", "amount": "1.00", "category": "a", "note": "", "tags": ""}]})
    run(db, "edit", "1", "--note", "x")
    assert json.loads(db.read_text())["expenses"][0]["tags"] == []


def test_non_integer_version_rejected(tmp_path):
    db = tmp_path / "db.json"
    write(db, {"version": "2", "next_id": 1, "expenses": []})
    code, _, err = run(db, "list")
    assert code == 1
    assert "error: unsupported database version" in err


def test_journal_entries_are_migrated(tmp_path):
    db = tmp_path / "db.json"
    old = {"id": "1", "date": "2024-03-01", "amount": "1.00", "category": "a", "note": "", "tags": "x,y"}
    write(db, {"version": 1, "next_id": "2", "expenses": [],
               "journal": [{"command": "delete", "expenses": [old]}]})
    assert run(db, "undo")[1] == "Undid delete\n"
    data = json.loads(db.read_text())
    assert data["version"] == 2
    assert [(e["id"], e["tags"]) for e in data["expenses"]] == [(1, ["x", "y"])]
