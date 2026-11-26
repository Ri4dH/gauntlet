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


def test_duplicates_dropped_keeping_first_position(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--tag", "b", "--tag", "A", "--tag", "B", "--tag", "a")
    assert get_tags(expenses(db)[0]) == ["b", "a"]


def test_comma_in_tag_rejected(tmp_path):
    db = tmp_path / "db.json"
    code, _, err = run(db, "add", "1", "a", "--date", "2024-03-01", "--tag", "a,b")
    assert code == 1
    assert "error: invalid tag: a,b" in err


def test_untagged_expenses_excluded_by_tag_filter(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "add", "1", "a", "--date", "2024-03-02", "--tag", "x")
    assert ids(db, "--tag", "x") == [2]


def test_unicode_tag_and_combined_filters(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "food", "--date", "2024-03-01", "--tag", "Été")
    run(db, "add", "1", "fun", "--date", "2024-03-01", "--tag", "été")
    assert ids(db, "--tag", "ÉTÉ", "--category", "fun") == [2]


def test_tag_must_match_whole_tag(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--tag", "workshop")
    assert ids(db, "--tag", "work") == []
