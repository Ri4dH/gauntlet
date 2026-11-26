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


def test_rename_to_existing_fails(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "a")
    run(db, "category", "add", "b")
    code, _, err = run(db, "category", "rename", "a", "b")
    assert code == 1
    assert "error: category already exists: b" in err


def test_names_are_stripped_and_blank_rejected(tmp_path):
    db = tmp_path / "db.json"
    assert run(db, "category", "add", "  food ")[1] == "Category added: food\n"
    code, _, err = run(db, "category", "add", "   ")
    assert code == 1
    assert "error: invalid category" in err
    assert run(db, "add", "1", " food ", "--date", "2024-01-01")[0] == 0


def test_unicode_and_case(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "Café")
    assert run(db, "add", "1", "café", "--date", "2024-01-01")[0] == 1
    assert run(db, "add", "1", "Café", "--date", "2024-01-01")[0] == 0


def test_remove_after_rename_then_readd(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "a")
    run(db, "category", "rename", "a", "b")
    assert run(db, "category", "remove", "a")[0] == 1
    assert run(db, "category", "remove", "b")[0] == 0
    assert run(db, "category", "add", "b")[0] == 0


def test_rename_only_touches_matching_expenses(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "a")
    run(db, "category", "add", "ab")
    run(db, "add", "1", "a", "--date", "2024-01-01")
    run(db, "add", "1", "ab", "--date", "2024-01-01")
    run(db, "category", "rename", "a", "z")
    assert [e["category"] for e in expenses(db)] == ["z", "ab"]
