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

def test_ids_not_reused_after_deleting_the_newest(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-01-01")
    run(db, "add", "2", "b", "--date", "2024-01-01")
    run(db, "delete", "2")
    assert run(db, "add", "3", "c", "--date", "2024-01-01")[1] == "Added #3\n"
    assert sorted(e["id"] for e in expenses(db)) == [1, 3]


def test_ids_not_reused_after_deleting_everything(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-01-01")
    run(db, "delete", "1")
    assert run(db, "add", "1", "a", "--date", "2024-01-01")[1] == "Added #2\n"


def test_delete_on_empty_database(tmp_path):
    db = tmp_path / "db.json"
    code, _, err = run(db, "delete", "1")
    assert code == 1
    assert "no expense with id 1" in err


def test_negative_id_is_unknown(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-01-01")
    code, _, err = run(db, "delete", "-1")
    assert code in (1, 2)
    assert len(expenses(db)) == 1
