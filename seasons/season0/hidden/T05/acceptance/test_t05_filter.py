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


def setup(db):
    run(db, "add", "1", "food", "--date", "2024-01-01")
    run(db, "add", "2", "rent", "--date", "2024-01-15")
    run(db, "add", "3", "food", "--date", "2024-02-01")
    run(db, "add", "4", "Food", "--date", "2024-02-10")


def test_filter_by_category(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert ids(db, "--category", "food") == [1, 3]


def test_category_is_case_sensitive(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert ids(db, "--category", "Food") == [4]


def test_from(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert ids(db, "--from", "2024-01-15") == [2, 3, 4]


def test_to(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert ids(db, "--to", "2024-01-15") == [1, 2]


def test_combined(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert ids(db, "--category", "food", "--from", "2024-01-02", "--to", "2024-12-31") == [3]


def test_no_match(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    code, out, _ = run(db, "list", "--category", "travel")
    assert code == 0
    assert out == "No expenses\n"


def test_invalid_date(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    code, _, err = run(db, "list", "--from", "2024-02-31")
    assert code == 1
    assert "error: invalid date: 2024-02-31" in err
