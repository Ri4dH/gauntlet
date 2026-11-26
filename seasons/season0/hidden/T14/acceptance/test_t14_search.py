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
    run(db, "add", "1", "food", "--date", "2024-03-01", "--note", "Lunch with Ana")
    run(db, "add", "2", "food", "--date", "2024-03-02", "--note", "dinner")
    run(db, "add", "3", "fun", "--date", "2024-03-03", "--note", "LUNCH concert")
    run(db, "add", "4", "fun", "--date", "2024-03-04")


def test_substring_match(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert ids(db, "--search", "dinner") == [2]


def test_case_insensitive(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert ids(db, "--search", "lunch") == [1, 3]


def test_combines_with_category(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert ids(db, "--search", "lunch", "--category", "fun") == [3]


def test_no_match(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert run(db, "list", "--search", "zebra")[1] == "No expenses\n"


def test_middle_of_word(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert ids(db, "--search", "nce") == [3]
