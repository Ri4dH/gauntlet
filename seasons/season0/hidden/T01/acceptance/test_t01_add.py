import contextlib
import io
import json
from datetime import date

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


def test_add_prints_id_and_stores_expense(tmp_path):
    db = tmp_path / "db.json"
    code, out, err = run(db, "add", "12.5", "food", "--date", "2024-03-01", "--note", "lunch")
    assert code == 0, err
    assert out == "Added #1\n"
    [e] = expenses(db)
    assert e["id"] == 1
    assert e["amount"] == "12.50"
    assert e["category"] == "food"
    assert e["date"] == "2024-03-01"
    assert e["note"] == "lunch"


def test_ids_increase(tmp_path):
    db = tmp_path / "db.json"
    assert run(db, "add", "1", "a", "--date", "2024-01-01")[1] == "Added #1\n"
    assert run(db, "add", "2", "b", "--date", "2024-01-01")[1] == "Added #2\n"
    assert run(db, "add", "3", "c", "--date", "2024-01-01")[1] == "Added #3\n"
    assert [e["id"] for e in expenses(db)] == [1, 2, 3]


def test_integer_amount_gets_two_decimals(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "7", "bus", "--date", "2024-01-01")
    assert expenses(db)[0]["amount"] == "7.00"


def test_default_date_is_today(tmp_path):
    db = tmp_path / "db.json"
    code, _, _ = run(db, "add", "3.20", "coffee")
    assert code == 0
    assert expenses(db)[0]["date"] == date.today().isoformat()


def test_note_defaults_to_empty(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "3.20", "coffee", "--date", "2024-01-01")
    assert expenses(db)[0]["note"] == ""


def test_invalid_amount_is_rejected(tmp_path):
    db = tmp_path / "db.json"
    code, out, err = run(db, "add", "abc", "food", "--date", "2024-01-01")
    assert code == 1
    assert "error: invalid amount: abc" in err
    assert expenses(db) == []


def test_invalid_date_is_rejected(tmp_path):
    db = tmp_path / "db.json"
    code, _, err = run(db, "add", "5", "food", "--date", "2024-13-01")
    assert code == 1
    assert "error: invalid date: 2024-13-01" in err
    assert expenses(db) == []


def test_category_is_stripped(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "5", "  rent  ", "--date", "2024-01-01")
    assert expenses(db)[0]["category"] == "rent"


def test_empty_category_is_rejected(tmp_path):
    db = tmp_path / "db.json"
    code, _, err = run(db, "add", "5", "   ", "--date", "2024-01-01")
    assert code == 1
    assert "error: invalid category" in err
    assert expenses(db) == []


def test_missing_arguments_is_a_usage_error(tmp_path):
    code, _, _ = run(tmp_path / "db.json", "add", "5")
    assert code == 2
