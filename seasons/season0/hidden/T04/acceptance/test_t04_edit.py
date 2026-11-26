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

def setup(db):
    run(db, "add", "10", "food", "--date", "2024-01-01", "--note", "old")
    run(db, "add", "20", "rent", "--date", "2024-01-02")


def one(db, i):
    return next(e for e in expenses(db) if e["id"] == i)


def test_edit_amount(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    code, out, err = run(db, "edit", "1", "--amount", "12.5")
    assert code == 0, err
    assert out == "Updated #1\n"
    e = one(db, 1)
    assert e["amount"] == "12.50"
    assert (e["category"], e["date"], e["note"]) == ("food", "2024-01-01", "old")


def test_edit_category_date_note(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert run(db, "edit", "1", "--category", " fun ", "--date", "2024-02-03", "--note", "new")[0] == 0
    e = one(db, 1)
    assert (e["amount"], e["category"], e["date"], e["note"]) == ("10.00", "fun", "2024-02-03", "new")


def test_other_expenses_unchanged(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    run(db, "edit", "1", "--amount", "1")
    assert one(db, 2)["amount"] == "20.00"


def test_invalid_amount_leaves_expense_unchanged(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    code, _, err = run(db, "edit", "1", "--amount", "-3")
    assert code == 1
    assert "error: invalid amount" in err
    assert one(db, 1)["amount"] == "10.00"


def test_unknown_id(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    code, _, err = run(db, "edit", "7", "--note", "x")
    assert code == 1
    assert "error: no expense with id 7" in err


def test_no_options_is_usage_error(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    code, _, err = run(db, "edit", "1")
    assert code == 2
    assert "error: nothing to edit" in err
