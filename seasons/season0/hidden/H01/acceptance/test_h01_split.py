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


def test_split_replaces_expense(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "30", "shopping", "--date", "2024-03-01", "--note", "market")
    code, out, err = run(db, "split", "1", "food=20", "home=10")
    assert code == 0, err
    assert out == "Split #1 into #2, #3\n"
    got = [(e["id"], e["category"], e["amount"], e["date"], e["note"]) for e in expenses(db)]
    assert got == [(2, "food", "20.00", "2024-03-01", "market"), (3, "home", "10.00", "2024-03-01", "market")]


def test_amounts_must_add_up(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "30", "shopping", "--date", "2024-03-01")
    code, _, err = run(db, "split", "1", "food=20", "home=9.99")
    assert code == 1
    assert "error: split amounts must add up to 30.00" in err
    assert [e["id"] for e in expenses(db)] == [1]


def test_needs_two_parts(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "30", "shopping", "--date", "2024-03-01")
    code, _, err = run(db, "split", "1", "food=30")
    assert code == 1
    assert "error: need at least two parts" in err


def test_unknown_id(tmp_path):
    db = tmp_path / "db.json"
    code, _, err = run(db, "split", "4", "a=1", "b=1")
    assert code == 1
    assert "error: no expense with id 4" in err


def test_invalid_part(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "2", "x", "--date", "2024-03-01")
    code, _, err = run(db, "split", "1", "a=1", "b1")
    assert code == 1
    assert "error: invalid part: b1" in err
