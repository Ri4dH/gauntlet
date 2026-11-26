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


def test_exactly_at_budget_is_not_over(tmp_path):
    db = tmp_path / "db.json"
    run(db, "budget", "set", "food", "50", "--month", "2024-03")
    run(db, "add", "20", "food", "--date", "2024-03-01")
    assert run(db, "add", "30", "food", "--date", "2024-03-02")[1] == "Added #2\n"
    out = run(db, "add", "0.01", "food", "--date", "2024-03-03")[1]
    assert out == "Added #3\nWarning: over budget for food in 2024-03 (spent 50.01 of 50.00)\n"


def test_budget_only_applies_to_its_month(tmp_path):
    db = tmp_path / "db.json"
    run(db, "budget", "set", "food", "10", "--month", "2024-03")
    assert run(db, "add", "50", "food", "--date", "2024-04-01")[1] == "Added #1\n"
    assert run(db, "add", "50", "food", "--date", "2024-02-29")[1] == "Added #2\n"


def test_negative_remaining(tmp_path):
    db = tmp_path / "db.json"
    run(db, "budget", "set", "food", "10", "--month", "2024-03")
    run(db, "add", "15", "food", "--date", "2024-03-01")
    assert "food 15.00 (budget 10.00, remaining -5.00)" in run(db, "summary", "--month", "2024-03")[1]


def test_large_budget_formatting(tmp_path):
    db = tmp_path / "db.json"
    assert run(db, "budget", "set", "rent", "2500", "--month", "2024-03")[1] == "Budget set: rent 2024-03 2,500.00\n"
    run(db, "add", "1200.5", "rent", "--date", "2024-03-01")
    assert "rent 1,200.50 (budget 2,500.00, remaining 1,299.50)" in run(db, "summary", "--month", "2024-03")[1]
