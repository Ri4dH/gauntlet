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


def test_bounds_are_inclusive_on_both_ends(tmp_path):
    db = tmp_path / "db.json"
    for d in ["2024-03-09", "2024-03-10", "2024-03-20", "2024-03-21"]:
        run(db, "add", "1", "x", "--date", d)
    assert ids(db, "--from", "2024-03-10", "--to", "2024-03-20") == [2, 3]


def test_from_equals_to(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "x", "--date", "2024-02-29")
    run(db, "add", "1", "x", "--date", "2024-03-01")
    assert ids(db, "--from", "2024-02-29", "--to", "2024-02-29") == [1]


def test_from_after_to_matches_nothing(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "x", "--date", "2024-03-01")
    code, out, _ = run(db, "list", "--from", "2024-04-01", "--to", "2024-03-01")
    assert code == 0
    assert out == "No expenses\n"


def test_unicode_category_filter(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "café", "--date", "2024-03-01")
    run(db, "add", "1", "cafe", "--date", "2024-03-01")
    assert ids(db, "--category", "café") == [1]
