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


def test_budget_set(tmp_path):
    db = tmp_path / "db.json"
    code, out, err = run(db, "budget", "set", "food", "100", "--month", "2024-03")
    assert code == 0, err
    assert out == "Budget set: food 2024-03 100.00\n"


def test_warning_when_over_budget(tmp_path):
    db = tmp_path / "db.json"
    run(db, "budget", "set", "food", "50", "--month", "2024-03")
    assert run(db, "add", "30", "food", "--date", "2024-03-01")[1] == "Added #1\n"
    code, out, _ = run(db, "add", "25", "food", "--date", "2024-03-20")
    assert code == 0
    assert out == "Added #2\nWarning: over budget for food in 2024-03 (spent 55.00 of 50.00)\n"
    assert len(expenses(db)) == 2


def test_no_warning_without_budget(tmp_path):
    db = tmp_path / "db.json"
    run(db, "budget", "set", "food", "10", "--month", "2024-03")
    assert run(db, "add", "500", "rent", "--date", "2024-03-01")[1] == "Added #1\n"


def test_summary_shows_budget_and_remaining(tmp_path):
    db = tmp_path / "db.json"
    run(db, "budget", "set", "food", "100", "--month", "2024-03")
    run(db, "add", "40", "food", "--date", "2024-03-01")
    run(db, "add", "60", "rent", "--date", "2024-03-01")
    out = run(db, "summary", "--month", "2024-03")[1]
    assert out == "rent 60.00\nfood 40.00 (budget 100.00, remaining 60.00)\nTOTAL 100.00\n"


def test_budget_replaced(tmp_path):
    db = tmp_path / "db.json"
    run(db, "budget", "set", "food", "100", "--month", "2024-03")
    run(db, "budget", "set", "food", "20", "--month", "2024-03")
    run(db, "add", "10", "food", "--date", "2024-03-01")
    assert "(budget 20.00, remaining 10.00)" in run(db, "summary", "--month", "2024-03")[1]


def test_invalid_budget_input(tmp_path):
    db = tmp_path / "db.json"
    assert run(db, "budget", "set", "food", "-1", "--month", "2024-03")[0] == 1
    assert run(db, "budget", "set", "food", "10", "--month", "2024-3")[0] == 1
    assert run(db, "budget", "set", "food", "10")[0] == 2


def test_registered_categories_enforced(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "food")
    code, _, err = run(db, "budget", "set", "toys", "10", "--month", "2024-03")
    assert code == 1
    assert "error: unknown category: toys" in err
