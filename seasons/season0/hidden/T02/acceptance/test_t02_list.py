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
HEADER = "  ID  DATE            AMOUNT  CATEGORY      NOTE"


def lines(out):
    return out.splitlines()


def test_empty_database(tmp_path):
    code, out, _ = run(tmp_path / "db.json", "list")
    assert code == 0
    assert out == "No expenses\n"


def test_header(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "5", "food", "--date", "2024-01-02")
    code, out, _ = run(db, "list")
    assert code == 0
    assert lines(out)[0] == HEADER


def test_single_row_format(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "12.5", "food", "--date", "2024-01-02", "--note", "lunch")
    assert lines(run(db, "list")[1])[1] == "   1  2024-01-02       12.50  food          lunch"


def test_row_without_note_has_no_trailing_space(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "3", "bus", "--date", "2024-01-02")
    assert lines(run(db, "list")[1])[1] == "   1  2024-01-02        3.00  bus"


def test_sorted_by_date(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "add", "2", "b", "--date", "2024-01-01")
    run(db, "add", "3", "c", "--date", "2024-02-01")
    rows = lines(run(db, "list")[1])[1:]
    assert [r.split()[0] for r in rows] == ["2", "3", "1"]


def test_every_expense_is_listed(tmp_path):
    db = tmp_path / "db.json"
    for i in range(5):
        run(db, "add", str(i + 1), "cat", "--date", "2024-01-01")
    assert len(lines(run(db, "list")[1])) == 6
