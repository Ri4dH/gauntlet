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


def test_moves_old_expenses(tmp_path):
    db, arc = tmp_path / "db.json", tmp_path / "archive.json"
    run(db, "add", "1", "a", "--date", "2023-12-31")
    run(db, "add", "2", "b", "--date", "2024-01-01")
    run(db, "add", "3", "c", "--date", "2023-06-01")
    code, out, err = run(db, "archive", "--before", "2024-01-01", "--to", str(arc))
    assert code == 0, err
    assert out == f"Archived 2 expenses to {arc}\n"
    assert [e["id"] for e in expenses(db)] == [2]
    assert [(e["id"], e["category"]) for e in expenses(arc)] == [(1, "c"), (2, "a")]


def test_appends_to_existing_archive(tmp_path):
    db, arc = tmp_path / "db.json", tmp_path / "archive.json"
    run(arc, "add", "9", "old", "--date", "2020-01-01")
    run(db, "add", "1", "a", "--date", "2023-01-01")
    run(db, "archive", "--before", "2024-01-01", "--to", str(arc))
    assert [(e["id"], e["category"]) for e in expenses(arc)] == [(1, "old"), (2, "a")]


def test_nothing_to_archive(tmp_path):
    db, arc = tmp_path / "db.json", tmp_path / "archive.json"
    run(db, "add", "1", "a", "--date", "2024-05-01")
    code, out, _ = run(db, "archive", "--before", "2024-01-01", "--to", str(arc))
    assert code == 0
    assert out == f"Archived 0 expenses to {arc}\n"
    assert not arc.exists()


def test_same_file_rejected(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2023-01-01")
    code, _, err = run(db, "archive", "--before", "2024-01-01", "--to", str(db))
    assert code == 1
    assert "error: the archive must be a different file" in err


def test_undo_archive(tmp_path):
    db, arc = tmp_path / "db.json", tmp_path / "archive.json"
    run(db, "add", "1", "a", "--date", "2023-01-01")
    run(db, "add", "2", "b", "--date", "2024-02-01")
    run(db, "archive", "--before", "2024-01-01", "--to", str(arc))
    code, out, _ = run(db, "undo")
    assert code == 0
    assert out == "Undid archive\n"
    assert [e["id"] for e in expenses(db)] == [1, 2]
    assert expenses(arc) == []
