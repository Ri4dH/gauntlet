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


def test_ids_not_reused_after_undo(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "add", "2", "b", "--date", "2024-03-01")
    run(db, "undo")
    assert run(db, "add", "3", "c", "--date", "2024-03-01")[1] == "Added #3\n"


def test_undo_after_import(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    path = tmp_path / "in.csv"
    path.write_text("date,amount,category\n2024-03-02,2,b\n2024-03-03,3,c\n", encoding="utf-8")
    assert run(db, "import", "--csv", str(path))[0] == 0
    assert run(db, "undo")[1] == "Undid import\n"
    assert [e["id"] for e in expenses(db)] == [1]


def test_undo_after_materialize_allows_rematerializing(tmp_path):
    db = tmp_path / "db.json"
    run(db, "recurring", "add", "5", "gym", "--every", "weekly", "--start", "2024-03-01")
    run(db, "recurring", "materialize", "--until", "2024-03-15")
    assert run(db, "undo")[1] == "Undid materialize\n"
    assert expenses(db) == []
    assert run(db, "recurring", "materialize", "--until", "2024-03-15")[1] == "Materialized 3 expenses\n"


def test_non_undoable_commands_are_skipped(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "category", "add", "a")
    run(db, "budget", "set", "a", "10", "--month", "2024-03")
    assert run(db, "undo")[1] == "Undid add\n"
    assert expenses(db) == []
    assert run(db, "add", "1", "z", "--date", "2024-03-01")[0] == 1  # registry kept


def test_undo_restores_exact_values(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1234.5", "café", "--date", "2024-02-29", "--note", "naïve")
    before = expenses(db)
    run(db, "edit", "1", "--category", "other", "--date", "2024-03-01")
    run(db, "undo")
    assert expenses(db) == before
