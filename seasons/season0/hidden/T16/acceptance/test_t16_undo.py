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


def test_undo_add(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "add", "2", "b", "--date", "2024-03-01")
    code, out, err = run(db, "undo")
    assert code == 0, err
    assert out == "Undid add\n"
    assert [e["id"] for e in expenses(db)] == [1]


def test_undo_edit(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--note", "before")
    run(db, "edit", "1", "--amount", "9", "--note", "after")
    assert run(db, "undo")[1] == "Undid edit\n"
    e = expenses(db)[0]
    assert (e["amount"], e["note"]) == ("1.00", "before")


def test_undo_delete(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--note", "keep me")
    run(db, "delete", "1")
    assert run(db, "undo")[1] == "Undid delete\n"
    [e] = expenses(db)
    assert (e["id"], e["note"]) == (1, "keep me")


def test_repeated_undo_walks_back(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "add", "2", "b", "--date", "2024-03-01")
    run(db, "delete", "1")
    assert run(db, "undo")[1] == "Undid delete\n"
    assert run(db, "undo")[1] == "Undid add\n"
    assert run(db, "undo")[1] == "Undid add\n"
    assert expenses(db) == []


def test_nothing_to_undo(tmp_path):
    db = tmp_path / "db.json"
    code, _, err = run(db, "undo")
    assert code == 1
    assert "error: nothing to undo" in err
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "undo")
    assert run(db, "undo")[0] == 1


def test_failed_commands_are_not_journaled(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    assert run(db, "delete", "42")[0] == 1
    assert run(db, "add", "-1", "a")[0] == 1
    assert run(db, "undo")[1] == "Undid add\n"
    assert expenses(db) == []
