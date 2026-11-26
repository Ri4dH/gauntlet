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
    return run(db, "report", "--year", year)[1]


def test_rounds_half_up_to_one_decimal(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "2000", "a", "--date", "2023-05-01")
    run(db, "add", "2001", "a", "--date", "2024-05-01")
    run(db, "add", "3", "b", "--date", "2023-05-01")
    run(db, "add", "4", "b", "--date", "2024-05-01")
    assert report(db, "2024") == "2024-05 a 2,001.00 +0.1%\n2024-05 b 4.00 +33.3%\n"


def test_unchanged_is_zero_percent(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "5", "a", "--date", "2023-07-01")
    run(db, "add", "5", "a", "--date", "2024-07-31")
    assert report(db, "2024") == "2024-07 a 5.00 0.0%\n"


def test_previous_year_only_categories_not_listed(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "5", "gone", "--date", "2023-07-01")
    run(db, "add", "5", "new", "--date", "2024-07-01")
    assert report(db, "2024") == "2024-07 new 5.00 n/a\n"


def test_leap_day_and_year_boundaries(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "a", "--date", "2023-02-28")
    run(db, "add", "15", "a", "--date", "2024-02-29")
    run(db, "add", "99", "a", "--date", "2023-12-31")
    run(db, "add", "1", "a", "--date", "2024-01-01")
    run(db, "add", "7", "a", "--date", "2025-01-01")
    assert report(db, "2024") == "2024-01 a 1.00 n/a\n2024-02 a 15.00 +50.0%\n"


def test_category_names_compared_exactly(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "5", "Food", "--date", "2023-07-01")
    run(db, "add", "5", "food", "--date", "2024-07-01")
    assert report(db, "2024") == "2024-07 food 5.00 n/a\n"
