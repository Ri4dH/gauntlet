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


def report(db, year):
    return run(db, "report", "--year", year)


def test_change_against_previous_year(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "100", "food", "--date", "2023-03-10")
    run(db, "add", "125", "food", "--date", "2024-03-05")
    code, out, err = report(db, "2024")
    assert code == 0, err
    assert out == "2024-03 food 125.00 +25.0%\n"


def test_decrease(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "200", "rent", "--date", "2023-01-01")
    run(db, "add", "150", "rent", "--date", "2024-01-01")
    assert report(db, "2024")[1] == "2024-01 rent 150.00 -25.0%\n"


def test_no_previous_value(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "fun", "--date", "2024-02-01")
    assert report(db, "2024")[1] == "2024-02 fun 10.00 n/a\n"


def test_sorted_by_month_then_category(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "b", "--date", "2024-02-01")
    run(db, "add", "1", "a", "--date", "2024-02-02")
    run(db, "add", "1", "z", "--date", "2024-01-01")
    lines = report(db, "2024")[1].splitlines()
    assert [line.split()[:2] for line in lines] == [["2024-01", "z"], ["2024-02", "a"], ["2024-02", "b"]]


def test_no_expenses_for_year(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2023-02-01")
    code, out, _ = report(db, "2024")
    assert code == 0
    assert out == "No expenses for 2024\n"


def test_invalid_year(tmp_path):
    db = tmp_path / "db.json"
    code, _, err = report(db, "24")
    assert code == 1
    assert "error: invalid year: 24" in err
    assert run(db, "report")[0] == 2
