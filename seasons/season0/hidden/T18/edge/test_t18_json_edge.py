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


def test_no_thousands_separators(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1234.5", "rent", "--date", "2024-03-01")
    assert json.loads(run(db, "list", "--json")[1])[0]["amount"] == "1234.50"
    doc = json.loads(run(db, "summary", "--month", "2024-03", "--json")[1])
    assert doc["total"] == "1234.50"


def test_exact_keys(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--tag", "x", "--currency", "EUR")
    [item] = json.loads(run(db, "list", "--json")[1])
    assert set(item) == {"id", "date", "amount", "category", "note"}


def test_unicode_survives(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "café", "--date", "2024-03-01", "--note", "\"quoted\" ☕")
    [item] = json.loads(run(db, "list", "--json")[1])
    assert (item["category"], item["note"]) == ("café", "\"quoted\" ☕")


def test_summary_json_tie_order(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "5", "b", "--date", "2024-03-01")
    run(db, "add", "5", "a", "--date", "2024-03-01")
    doc = json.loads(run(db, "summary", "--month", "2024-03", "--json")[1])
    assert [c["category"] for c in doc["categories"]] == ["a", "b"]


def test_errors_stay_text(tmp_path):
    code, out, err = run(tmp_path / "db.json", "summary", "--month", "2024-13", "--json")
    assert code == 1
    assert out == ""
    assert "error: invalid month" in err
