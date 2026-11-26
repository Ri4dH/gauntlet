import contextlib
import io
import json

from tally.cli import main
from tally.tags import get_tags


def run(db, *args):
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = main(["--db", str(db), *args])
    return code, out.getvalue(), err.getvalue()


def expenses(db):
    if not db.exists():
        return []
    return json.loads(db.read_text(encoding="utf-8"))["expenses"]


def ids(db, *args):
    out = run(db, "list", *args)[1]
    if out == "No expenses\n":
        return []
    return [int(line.split()[0]) for line in out.splitlines()[1:]]


def test_add_with_tags(tmp_path):
    db = tmp_path / "db.json"
    assert run(db, "add", "1", "a", "--date", "2024-03-01", "--tag", "work", "--tag", "travel")[0] == 0
    assert get_tags(expenses(db)[0]) == ["work", "travel"]


def test_tags_lowercased(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--tag", "Work")
    assert get_tags(expenses(db)[0]) == ["work"]


def test_no_tags(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    assert get_tags(expenses(db)[0]) == []


def test_list_by_tag(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--tag", "work")
    run(db, "add", "1", "a", "--date", "2024-03-02", "--tag", "home")
    run(db, "add", "1", "a", "--date", "2024-03-03", "--tag", "work", "--tag", "home")
    assert ids(db, "--tag", "work") == [1, 3]
    assert ids(db, "--tag", "work", "--tag", "home") == [3]


def test_list_tag_is_normalized(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--tag", "work")
    assert ids(db, "--tag", " WORK ") == [1]


def test_invalid_tag(tmp_path):
    db = tmp_path / "db.json"
    code, _, err = run(db, "add", "1", "a", "--date", "2024-03-01", "--tag", "  ")
    assert code == 1
    assert "error: invalid tag" in err
    assert expenses(db) == []
