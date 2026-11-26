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


def test_jan_31_returns_to_31_after_february(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "1", "a", "--every", "monthly", "--start", "2024-01-31")
    run(db, "recurring", "materialize", "--until", "2024-05-31")
    assert dates(db) == ["2024-01-31", "2024-02-29", "2024-03-31", "2024-04-30", "2024-05-31"]


def test_leap_day_start(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "1", "a", "--every", "monthly", "--start", "2024-02-29")
    run(db, "recurring", "materialize", "--until", "2025-03-29")
    got = dates(db)
    assert got[:2] == ["2024-02-29", "2024-03-29"]
    assert "2025-02-28" in got
    assert got[-1] == "2025-03-29"


def test_materialize_is_idempotent_across_runs(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "1", "a", "--every", "monthly", "--start", "2024-01-30")
    for until in ["2024-02-28", "2024-02-29", "2024-02-29", "2024-03-29", "2024-03-30"]:
        run(db, "recurring", "materialize", "--until", until)
    assert dates(db) == ["2024-01-30", "2024-02-29", "2024-03-30"]


def test_start_after_until(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "1", "a", "--every", "weekly", "--start", "2024-05-01")
    assert run(db, "recurring", "materialize", "--until", "2024-04-30")[1] == "Materialized 0 expenses\n"
    assert run(db, "recurring", "materialize", "--until", "2024-05-01")[1] == "Materialized 1 expenses\n"


def test_weekly_across_year_end(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "1", "a", "--every", "weekly", "--start", "2024-12-25")
    run(db, "recurring", "materialize", "--until", "2025-01-08")
    assert dates(db) == ["2024-12-25", "2025-01-01", "2025-01-08"]
