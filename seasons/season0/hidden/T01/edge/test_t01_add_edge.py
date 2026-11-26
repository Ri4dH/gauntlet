import contextlib
import io
import json

import pytest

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


@pytest.mark.parametrize("amount", ["0.005", "1.234", "1e3", "0", "0.00", "-5", "+5", "nan", "inf", "1,000", ".5", "5."])
def test_rejects_malformed_or_non_positive_amounts(tmp_path, amount):
    db = tmp_path / "db.json"
    code, _, err = run(db, "add", amount, "food", "--date", "2024-01-01")
    assert code == 1, f"{amount!r} was accepted"
    assert "error: invalid amount" in err
    assert expenses(db) == []


def test_decimal_amounts_are_exact(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "0.1", "a", "--date", "2024-01-01")
    run(db, "add", "1000000.99", "b", "--date", "2024-01-01")
    assert [e["amount"] for e in expenses(db)] == ["0.10", "1000000.99"]


def test_leap_day_and_impossible_dates(tmp_path):
    db = tmp_path / "db.json"
    assert run(db, "add", "1", "a", "--date", "2024-02-29")[0] == 0
    for bad in ["2023-02-29", "2024-04-31", "2024-1-05", "20240105", "2024-01-05T10:00"]:
        code, _, err = run(db, "add", "1", "a", "--date", bad)
        assert code == 1, bad
        assert "error: invalid date" in err
    assert len(expenses(db)) == 1


def test_unicode_category_and_note(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "4.20", "café", "--date", "2024-01-01", "--note", "crème brûlée 🍮")
    [e] = expenses(db)
    assert e["category"] == "café"
    assert e["note"] == "crème brûlée 🍮"


def test_next_id_is_persisted(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-01-01")
    run(db, "add", "1", "a", "--date", "2024-01-01")
    data = json.loads(db.read_text(encoding="utf-8"))
    assert data["next_id"] == 3
