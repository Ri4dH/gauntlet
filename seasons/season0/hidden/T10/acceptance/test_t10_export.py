import contextlib
import csv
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


def export(db, tmp_path):
    path = tmp_path / "out.csv"
    code, out, err = run(db, "export", "--csv", str(path))
    return code, out, err, path


def test_header_and_rows(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "12.5", "food", "--date", "2024-03-02", "--note", "lunch")
    run(db, "add", "3", "bus", "--date", "2024-03-01")
    code, out, err, path = export(db, tmp_path)
    assert code == 0, err
    assert path.read_bytes() == b"id,date,amount,category,note\r\n2,2024-03-01,3.00,bus,\r\n1,2024-03-02,12.50,food,lunch\r\n"


def test_prints_count(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "add", "2", "b", "--date", "2024-03-01")
    _, out, _, path = export(db, tmp_path)
    assert out == f"Exported 2 expenses to {path}\n"


def test_round_trips_through_csv_module(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1234.5", "rent", "--date", "2024-03-01", "--note", "march")
    _, _, _, path = export(db, tmp_path)
    with open(path, newline="", encoding="utf-8") as f:
        rows = list(csv.reader(f))
    assert rows == [["id", "date", "amount", "category", "note"], ["1", "2024-03-01", "1234.50", "rent", "march"]]


def test_sorted_by_date_then_id(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-05")
    run(db, "add", "1", "b", "--date", "2024-03-01")
    run(db, "add", "1", "c", "--date", "2024-03-05")
    _, _, _, path = export(db, tmp_path)
    ids = [line.split(",")[0] for line in path.read_text(encoding="utf-8").splitlines()[1:]]
    assert ids == ["2", "1", "3"]


def test_unwritable_path(tmp_path):
    db = tmp_path / "db.json"
    code, _, err = run(db, "export", "--csv", str(tmp_path / "missing" / "out.csv"))
    assert code == 1
    assert "error: cannot write" in err
