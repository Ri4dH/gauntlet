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


def ids(db, *args):
    out = run(db, "list", *args)[1]
    if out == "No expenses\n":
        return []
    return [int(line.split()[0]) for line in out.splitlines()[1:]]


def test_casefold_eszett(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--note", "Hauptstraße 5")
    assert ids(db, "--search", "STRASSE") == [1]
    assert ids(db, "--search", "straße") == [1]


def test_casefold_greek_sigma(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--note", "ΟΔΟΣ")
    assert ids(db, "--search", "οδος") == [1]


def test_empty_notes_never_match(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    assert ids(db, "--search", "a") == []


def test_combines_with_dates(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--note", "taxi")
    run(db, "add", "1", "a", "--date", "2024-03-05", "--note", "taxi")
    assert ids(db, "--search", "TAXI", "--from", "2024-03-02") == [2]
