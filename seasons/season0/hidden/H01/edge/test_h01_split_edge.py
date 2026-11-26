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


def test_three_way_cents(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "0.10", "x", "--date", "2024-03-01")
    assert run(db, "split", "1", "a=0.03", "b=0.03", "c=0.04")[0] == 0
    assert [e["amount"] for e in expenses(db)] == ["0.03", "0.03", "0.04"]


def test_keeps_tags_and_currency(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "x", "--date", "2024-03-01", "--tag", "trip", "--currency", "EUR")
    run(db, "split", "1", "a=4", "b=6")
    for e in expenses(db):
        assert get_tags(e) == ["trip"]
        assert e["currency"] == "EUR"


def test_last_equals_sign_splits(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "3", "x", "--date", "2024-03-01")
    assert run(db, "split", "1", "a=b=1", "c=2")[0] == 0
    assert [e["category"] for e in expenses(db)] == ["a=b", "c"]


def test_invalid_amount_changes_nothing(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "3", "x", "--date", "2024-03-01")
    assert run(db, "split", "1", "a=1.005", "b=1.995")[0] == 1
    assert [e["id"] for e in expenses(db)] == [1]


def test_split_position_and_registry(tmp_path):
    db = tmp_path / "db.json"
    run(db, "category", "add", "x")
    run(db, "category", "add", "a")
    run(db, "add", "1", "x", "--date", "2024-03-01")
    run(db, "add", "2", "x", "--date", "2024-03-02")
    assert run(db, "split", "2", "a=1", "zzz=1")[0] == 1
    assert run(db, "split", "2", "a=1", "x=1")[0] == 0
    assert [e["id"] for e in expenses(db)] == [1, 3, 4]
