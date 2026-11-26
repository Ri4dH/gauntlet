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
    return run(db, "stats", "--category", category)


def test_odd_count(tmp_path):
    db = tmp_path / "db.json"
    for a in ["1", "2", "6"]:
        run(db, "add", a, "food", "--date", "2024-03-01")
    code, out, err = stats(db, "food")
    assert code == 0, err
    assert out == "count 3\nmean 3.00\nmedian 2.00\n"


def test_even_count_median(tmp_path):
    db = tmp_path / "db.json"
    for a in ["1", "2", "3", "10"]:
        run(db, "add", a, "food", "--date", "2024-03-01")
    assert stats(db, "food")[1] == "count 4\nmean 4.00\nmedian 2.50\n"


def test_only_that_category(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "5", "food", "--date", "2024-03-01")
    run(db, "add", "500", "rent", "--date", "2024-03-01")
    assert stats(db, "food")[1] == "count 1\nmean 5.00\nmedian 5.00\n"


def test_no_expenses(tmp_path):
    code, out, _ = stats(tmp_path / "db.json", "food")
    assert code == 0
    assert out == "No expenses in category food\n"


def test_category_required(tmp_path):
    assert run(tmp_path / "db.json", "stats")[0] == 2
