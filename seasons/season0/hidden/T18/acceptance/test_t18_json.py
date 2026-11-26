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


def test_list_json(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "12.5", "food", "--date", "2024-03-02", "--note", "lunch")
    run(db, "add", "3", "bus", "--date", "2024-03-01")
    code, out, err = run(db, "list", "--json")
    assert code == 0, err
    assert json.loads(out) == [
        {"id": 2, "date": "2024-03-01", "amount": "3.00", "category": "bus", "note": ""},
        {"id": 1, "date": "2024-03-02", "amount": "12.50", "category": "food", "note": "lunch"},
    ]


def test_list_json_empty(tmp_path):
    code, out, _ = run(tmp_path / "db.json", "list", "--json")
    assert code == 0
    assert json.loads(out) == []


def test_list_json_respects_filters(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "add", "1", "b", "--date", "2024-03-02")
    assert [e["id"] for e in json.loads(run(db, "list", "--json", "--category", "b")[1])] == [2]


def test_summary_json(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "food", "--date", "2024-03-01")
    run(db, "add", "20", "rent", "--date", "2024-03-02")
    code, out, _ = run(db, "summary", "--month", "2024-03", "--json")
    assert code == 0
    doc = json.loads(out)
    assert doc["month"] == "2024-03"
    assert [(c["category"], c["total"]) for c in doc["categories"]] == [("rent", "20.00"), ("food", "10.00")]
    assert doc["total"] == "30.00"


def test_summary_json_empty_month(tmp_path):
    code, out, _ = run(tmp_path / "db.json", "summary", "--month", "2024-03", "--json")
    assert code == 0
    assert json.loads(out) == {"month": "2024-03", "categories": [], "total": "0.00"}


def test_amounts_are_strings(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "7", "a", "--date", "2024-03-01")
    assert json.loads(run(db, "list", "--json")[1])[0]["amount"] == "7.00"
