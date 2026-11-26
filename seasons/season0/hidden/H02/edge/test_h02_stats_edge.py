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


def stats(db, category):
    return run(db, "stats", "--category", category)[1]


def test_mean_rounds_half_up(tmp_path):
    db = tmp_path / "db.json"
    for a in ["0.01", "0.01", "0.02", "0.02"]:
        run(db, "add", a, "x", "--date", "2024-03-01")
    # mean 0.015 -> 0.02
    assert stats(db, "x") == "count 4\nmean 0.02\nmedian 0.02\n"


def test_repeating_decimal_mean(tmp_path):
    db = tmp_path / "db.json"
    for a in ["1", "1", "2"]:
        run(db, "add", a, "x", "--date", "2024-03-01")
    assert stats(db, "x") == "count 3\nmean 1.33\nmedian 1.00\n"


def test_large_values_formatted(tmp_path):
    db = tmp_path / "db.json"
    for a in ["1000", "3000"]:
        run(db, "add", a, "x", "--date", "2024-03-01")
    assert stats(db, "x") == "count 2\nmean 2,000.00\nmedian 2,000.00\n"


def test_median_unsorted_input(tmp_path):
    db = tmp_path / "db.json"
    for a in ["9", "1", "5", "3", "7"]:
        run(db, "add", a, "x", "--date", "2024-03-01")
    assert stats(db, "x").splitlines()[2] == "median 5.00"
