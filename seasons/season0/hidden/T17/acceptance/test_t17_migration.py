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


def write_v1(db, expenses_list, next_id=1, **extra):
    db.write_text(json.dumps({"version": 1, "next_id": next_id, "expenses": expenses_list, **extra}), encoding="utf-8")


def raw(db):
    return json.loads(db.read_text(encoding="utf-8"))


def test_new_databases_are_version_2(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    data = raw(db)
    assert data["version"] == 2
    assert data["expenses"][0]["tags"] == []


def test_v1_file_lists(tmp_path):
    db = tmp_path / "db.json"
    write_v1(db, [{"id": "1", "date": "2024-03-01", "amount": "5.00", "category": "food", "note": "x", "tags": "a,b"}], "2")
    code, out, err = run(db, "list", "--tag", "b")
    assert code == 0, err
    assert out.splitlines()[1].split()[0] == "1"


def test_v1_migrated_on_next_save(tmp_path):
    db = tmp_path / "db.json"
    write_v1(db, [{"id": "1", "date": "2024-03-01", "amount": "5.00", "category": "food", "note": "", "tags": "a,b"},
                  {"id": 2, "date": "2024-03-02", "amount": "6.00", "category": "food", "note": ""}], "3")
    assert run(db, "add", "1", "c", "--date", "2024-03-03", "--tag", "z")[1] == "Added #3\n"
    data = raw(db)
    assert data["version"] == 2
    assert data["next_id"] == 4
    assert [(e["id"], e["tags"]) for e in data["expenses"]] == [(1, ["a", "b"]), (2, []), (3, ["z"])]


def test_read_only_commands_do_not_rewrite(tmp_path):
    db = tmp_path / "db.json"
    write_v1(db, [{"id": 1, "date": "2024-03-01", "amount": "5.00", "category": "food", "note": "", "tags": "a"}], 2)
    before = db.read_bytes()
    run(db, "list")
    run(db, "summary", "--month", "2024-03")
    assert db.read_bytes() == before


def test_future_version_rejected(tmp_path):
    db = tmp_path / "db.json"
    db.write_text(json.dumps({"version": 3, "next_id": 1, "expenses": []}), encoding="utf-8")
    before = db.read_bytes()
    code, _, err = run(db, "add", "1", "a", "--date", "2024-03-01")
    assert code == 1
    assert "error: unsupported database version: 3" in err
    assert db.read_bytes() == before
    assert run(db, "list")[0] == 1


def test_missing_version_is_v1(tmp_path):
    db = tmp_path / "db.json"
    db.write_text(json.dumps({"next_id": "2", "expenses": [
        {"id": "1", "date": "2024-03-01", "amount": "5.00", "category": "a", "note": ""}]}), encoding="utf-8")
    run(db, "delete", "1")
    assert raw(db)["version"] == 2
