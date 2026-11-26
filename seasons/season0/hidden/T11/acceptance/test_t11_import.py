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


def write(tmp_path, text, name="in.csv"):
    path = tmp_path / name
    path.write_text(text, encoding="utf-8", newline="")
    return path


def test_imports_rows_in_order(tmp_path):
    db = tmp_path / "db.json"
    path = write(tmp_path, "date,amount,category,note\n2024-03-01,12.5,food,lunch\n2024-02-01,3,bus,\n")
    code, out, err = run(db, "import", "--csv", str(path))
    assert code == 0, err
    assert out == "Imported 2 expenses\n"
    got = [(e["id"], e["date"], e["amount"], e["category"], e["note"]) for e in expenses(db)]
    assert got == [(1, "2024-03-01", "12.50", "food", "lunch"), (2, "2024-02-01", "3.00", "bus", "")]


def test_ids_continue_after_existing(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-01-01")
    path = write(tmp_path, "date,amount,category\n2024-03-01,2,b\n")
    run(db, "import", "--csv", str(path))
    assert [e["id"] for e in expenses(db)] == [1, 2]


def test_invalid_row_imports_nothing(tmp_path):
    db = tmp_path / "db.json"
    path = write(tmp_path, "date,amount,category\n2024-03-01,5,a\n2024-03-02,abc,b\n")
    code, out, err = run(db, "import", "--csv", str(path))
    assert code == 1
    assert "line 3: invalid amount: abc" in err
    assert "error: nothing imported: 1 invalid rows" in err
    assert expenses(db) == []


def test_all_invalid_rows_reported(tmp_path):
    db = tmp_path / "db.json"
    path = write(tmp_path, "date,amount,category\n2024-02-30,5,a\n2024-03-01,5,a\n2024-03-01,5,\n")
    _, _, err = run(db, "import", "--csv", str(path))
    assert err.splitlines()[:2] == ["line 2: invalid date: 2024-02-30", "line 4: missing category"]


def test_missing_column(tmp_path):
    db = tmp_path / "db.json"
    path = write(tmp_path, "date,category\n2024-03-01,a\n")
    code, _, err = run(db, "import", "--csv", str(path))
    assert code == 1
    assert "error: missing column: amount" in err


def test_columns_any_order_and_case(tmp_path):
    db = tmp_path / "db.json"
    path = write(tmp_path, "Category , NOTE,Amount,Date,id\nfood,x,1.5,2024-03-01,99\n")
    assert run(db, "import", "--csv", str(path))[0] == 0
    e = expenses(db)[0]
    assert (e["id"], e["category"], e["note"], e["amount"]) == (1, "food", "x", "1.50")


def test_reimports_an_export(tmp_path):
    db = tmp_path / "db.json"
    path = write(tmp_path, "id,date,amount,category,note\r\n7,2024-03-01,2.00,a,\r\n")
    assert run(db, "import", "--csv", str(path))[1] == "Imported 1 expenses\n"
