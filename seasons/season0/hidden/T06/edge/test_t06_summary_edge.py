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

def summary(db, month):
    return run(db, "summary", "--month", month)[1]


def test_ties_sorted_by_name(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "5", "zoo", "--date", "2024-03-01")
    run(db, "add", "5", "apple", "--date", "2024-03-01")
    run(db, "add", "5", "mango", "--date", "2024-03-01")
    assert summary(db, "2024-03") == "apple 5.00\nmango 5.00\nzoo 5.00\nTOTAL 15.00\n"


def test_decimal_sums_are_exact(tmp_path):
    db = tmp_path / "db.json"
    for _ in range(10):
        run(db, "add", "0.10", "tea", "--date", "2024-03-01")
    run(db, "add", "0.20", "tea", "--date", "2024-03-01")
    assert summary(db, "2024-03") == "tea 1.20\nTOTAL 1.20\n"


def test_month_boundaries(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-01-31")
    run(db, "add", "2", "a", "--date", "2024-02-01")
    run(db, "add", "4", "a", "--date", "2024-02-29")
    run(db, "add", "8", "a", "--date", "2023-02-15")
    assert summary(db, "2024-02") == "a 6.00\nTOTAL 6.00\n"


def test_unicode_category(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "3", "épicerie", "--date", "2024-03-01")
    assert summary(db, "2024-03") == "épicerie 3.00\nTOTAL 3.00\n"


def test_empty_database(tmp_path):
    assert summary(tmp_path / "db.json", "2024-01") == "No expenses for 2024-01\n"
