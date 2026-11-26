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
    return run(db, "summary", "--month", month)


def test_totals_per_category(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "food", "--date", "2024-03-01")
    run(db, "add", "5.50", "food", "--date", "2024-03-15")
    run(db, "add", "20", "rent", "--date", "2024-03-02")
    code, out, err = summary(db, "2024-03")
    assert code == 0, err
    assert out == "rent 20.00\nfood 15.50\nTOTAL 35.50\n"


def test_sorted_by_total_descending(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "add", "3", "b", "--date", "2024-03-01")
    run(db, "add", "2", "c", "--date", "2024-03-01")
    assert summary(db, "2024-03")[1].splitlines()[:3] == ["b 3.00", "c 2.00", "a 1.00"]


def test_only_that_month_counts(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-02-29")
    run(db, "add", "2", "a", "--date", "2024-03-01")
    run(db, "add", "4", "a", "--date", "2024-04-01")
    assert summary(db, "2024-03")[1] == "a 2.00\nTOTAL 2.00\n"


def test_empty_month(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-02-01")
    code, out, _ = summary(db, "2024-03")
    assert code == 0
    assert out == "No expenses for 2024-03\n"


def test_invalid_month(tmp_path):
    db = tmp_path / "db.json"
    for bad in ["2024-13", "2024-3", "March"]:
        code, _, err = summary(db, bad)
        assert code == 1, bad
        assert f"error: invalid month: {bad}" in err


def test_month_is_required(tmp_path):
    assert run(tmp_path / "db.json", "summary")[0] == 2
