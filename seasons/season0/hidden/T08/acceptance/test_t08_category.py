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


def test_category_add(tmp_path):
    db = tmp_path / "db.json"
    code, out, err = run(db, "category", "add", "food")
    assert code == 0, err
    assert out == "Category added: food\n"


def test_category_add_duplicate(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "food")
    code, _, err = run(db, "category", "add", "food")
    assert code == 1
    assert "error: category already exists: food" in err


def test_add_rejects_unknown_once_registered(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "food")
    code, _, err = run(db, "add", "5", "toys", "--date", "2024-01-01")
    assert code == 1
    assert "error: unknown category: toys" in err
    assert expenses(db) == []
    assert run(db, "add", "5", "food", "--date", "2024-01-01")[0] == 0


def test_any_category_while_registry_empty(tmp_path):
    db = tmp_path / "db.json"
    assert run(db, "add", "5", "anything", "--date", "2024-01-01")[0] == 0


def test_rename_updates_expenses(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "food")
    run(db, "add", "5", "food", "--date", "2024-01-01")
    code, out, _ = run(db, "category", "rename", "food", "groceries")
    assert code == 0
    assert out == "Category renamed: food -> groceries\n"
    assert expenses(db)[0]["category"] == "groceries"
    assert run(db, "add", "1", "groceries", "--date", "2024-01-01")[0] == 0
    assert run(db, "add", "1", "food", "--date", "2024-01-01")[0] == 1


def test_rename_unknown(tmp_path):
    db = tmp_path / "db.json"
    code, _, err = run(db, "category", "rename", "a", "b")
    assert code == 1
    assert "error: unknown category: a" in err


def test_remove_unused(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "food")
    run(db, "category", "add", "fun")
    code, out, _ = run(db, "category", "remove", "fun")
    assert code == 0
    assert out == "Category removed: fun\n"
    assert run(db, "add", "1", "fun", "--date", "2024-01-01")[0] == 1


def test_remove_in_use_fails(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "food")
    run(db, "add", "5", "food", "--date", "2024-01-01")
    code, _, err = run(db, "category", "remove", "food")
    assert code == 1
    assert "error: category in use: food" in err


def test_subcommand_required(tmp_path):
    assert run(tmp_path / "db.json", "category")[0] == 2
