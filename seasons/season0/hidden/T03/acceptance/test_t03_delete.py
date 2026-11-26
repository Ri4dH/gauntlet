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

def setup(db, n=3):
    for i in range(1, n + 1):
        run(db, "add", str(i), f"c{i}", "--date", "2024-01-01")


def test_delete_removes_expense(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    code, out, err = run(db, "delete", "2")
    assert code == 0, err
    assert out == "Deleted #2\n"
    assert [e["id"] for e in expenses(db)] == [1, 3]


def test_delete_unknown_id(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    code, _, err = run(db, "delete", "9")
    assert code == 1
    assert "error: no expense with id 9" in err
    assert len(expenses(db)) == 3


def test_delete_non_integer_is_usage_error(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert run(db, "delete", "two")[0] == 2
    assert len(expenses(db)) == 3


def test_delete_last_expense(tmp_path):
    db = tmp_path / "db.json"
    setup(db, 1)
    assert run(db, "delete", "1")[0] == 0
    assert expenses(db) == []


def test_delete_twice_fails_second_time(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert run(db, "delete", "1")[0] == 0
    code, _, err = run(db, "delete", "1")
    assert code == 1
    assert "no expense with id 1" in err
