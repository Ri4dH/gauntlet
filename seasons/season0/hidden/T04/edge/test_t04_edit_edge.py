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
    run(db, "add", "10", "food", "--date", "2024-01-01", "--note", "keep")


def test_invalid_date_with_valid_amount_changes_nothing(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    code, _, err = run(db, "edit", "1", "--amount", "99", "--date", "2024-02-30")
    assert code == 1
    assert "error: invalid date" in err
    assert expenses(db)[0]["amount"] == "10.00"
    assert expenses(db)[0]["date"] == "2024-01-01"


def test_empty_note_clears_it(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert run(db, "edit", "1", "--note", "")[0] == 0
    assert expenses(db)[0]["note"] == ""


def test_three_decimals_rejected(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    assert run(db, "edit", "1", "--amount", "0.005")[0] == 1
    assert expenses(db)[0]["amount"] == "10.00"


def test_blank_category_rejected(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    code, _, err = run(db, "edit", "1", "--category", "  ")
    assert code == 1
    assert "error: invalid category" in err
    assert expenses(db)[0]["category"] == "food"


def test_unicode_note(tmp_path):
    db = tmp_path / "db.json"
    setup(db)
    run(db, "edit", "1", "--note", "Grüße 😀")
    assert expenses(db)[0]["note"] == "Grüße 😀"
