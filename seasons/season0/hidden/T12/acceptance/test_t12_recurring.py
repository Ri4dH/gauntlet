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


def dates(db):
    return [e["date"] for e in expenses(db)]


def test_recurring_add(tmp_path):
    db = tmp_path / "db.json"
    code, out, err = run(db, "recurring", "add", "9.99", "music", "--every", "monthly", "--start", "2024-01-05")
    assert code == 0, err
    assert out == "Added recurring #1\n"
    assert run(db, "recurring", "add", "1", "x", "--every", "weekly", "--start", "2024-01-05")[1] == "Added recurring #2\n"
    assert expenses(db) == []


def test_weekly_materialize_inclusive(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "5", "gym", "--every", "weekly", "--start", "2024-03-01")
    code, out, _ = run(db, "recurring", "materialize", "--until", "2024-03-15")
    assert code == 0
    assert out == "Materialized 3 expenses\n"
    assert dates(db) == ["2024-03-01", "2024-03-08", "2024-03-15"]


def test_monthly_materialize(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "9.99", "music", "--every", "monthly", "--start", "2024-01-05", "--note", "stream")
    run(db, "recurring", "materialize", "--until", "2024-03-31")
    assert dates(db) == ["2024-01-05", "2024-02-05", "2024-03-05"]
    e = expenses(db)[0]
    assert (e["amount"], e["category"], e["note"]) == ("9.99", "music", "stream")


def test_no_duplicates(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "5", "gym", "--every", "weekly", "--start", "2024-03-01")
    run(db, "recurring", "materialize", "--until", "2024-03-10")
    assert run(db, "recurring", "materialize", "--until", "2024-03-10")[1] == "Materialized 0 expenses\n"
    assert run(db, "recurring", "materialize", "--until", "2024-03-22")[1] == "Materialized 2 expenses\n"
    assert dates(db) == ["2024-03-01", "2024-03-08", "2024-03-15", "2024-03-22"]


def test_month_end_clamps(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "100", "rent", "--every", "monthly", "--start", "2023-01-31")
    run(db, "recurring", "materialize", "--until", "2023-02-28")
    assert dates(db) == ["2023-01-31", "2023-02-28"]


def test_ordered_by_date_then_rule(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "1", "b", "--every", "monthly", "--start", "2024-03-02")
    run(db, "recurring", "add", "1", "a", "--every", "weekly", "--start", "2024-03-01")
    run(db, "recurring", "materialize", "--until", "2024-03-08")
    assert [(e["id"], e["date"], e["category"]) for e in expenses(db)] == [
        (1, "2024-03-01", "a"), (2, "2024-03-02", "b"), (3, "2024-03-08", "a")]


def test_validation(tmp_path):
    db = tmp_path / "db.json"
    assert run(db, "recurring", "add", "0", "a", "--every", "weekly", "--start", "2024-03-01")[0] == 1
    assert run(db, "recurring", "add", "1", "a", "--every", "daily", "--start", "2024-03-01")[0] == 2
    assert run(db, "recurring", "add", "1", "a", "--every", "weekly", "--start", "2024-02-30")[0] == 1
    assert run(db, "recurring", "add", "1", "a", "--every", "weekly")[0] == 2
