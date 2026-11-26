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

MAPPING = {"columns": {"date": "Booking Date", "amount": "Amount", "category": "Type", "note": "Description"},
           "date_format": "%d/%m/%Y", "negative_is_expense": True, "default_category": "bank"}


def files(tmp_path, csv_text, mapping=MAPPING):
    c = tmp_path / "bank.csv"
    c.write_text(csv_text, encoding="utf-8")
    m = tmp_path / "map.json"
    m.write_text(json.dumps(mapping), encoding="utf-8")
    return str(c), str(m)


def test_maps_columns_and_dates(tmp_path):
    db = tmp_path / "db.json"
    c, m = files(tmp_path, "Booking Date,Amount,Type,Description\n05/03/2024,-12.50,food,Bakery\n")
    code, out, err = run(db, "import", "--csv", c, "--mapping", m)
    assert code == 0, err
    assert out == "Imported 1 expenses\n"
    e = expenses(db)[0]
    assert (e["date"], e["amount"], e["category"], e["note"]) == ("2024-03-05", "12.50", "food", "Bakery")


def test_income_is_skipped(tmp_path):
    db = tmp_path / "db.json"
    c, m = files(tmp_path, "Booking Date,Amount,Type,Description\n01/03/2024,2500.00,salary,Pay\n02/03/2024,-3,food,x\n")
    code, out, _ = run(db, "import", "--csv", c, "--mapping", m)
    assert code == 0
    assert out == "Imported 1 expenses\nSkipped 1 rows that were not expenses\n"


def test_default_category(tmp_path):
    db = tmp_path / "db.json"
    c, m = files(tmp_path, "Booking Date,Amount,Type,Description\n01/03/2024,-3,,fee\n")
    run(db, "import", "--csv", c, "--mapping", m)
    assert expenses(db)[0]["category"] == "bank"


def test_bad_date_imports_nothing(tmp_path):
    db = tmp_path / "db.json"
    c, m = files(tmp_path, "Booking Date,Amount,Type,Description\n01/03/2024,-3,a,\n2024-03-02,-3,a,\n")
    code, _, err = run(db, "import", "--csv", c, "--mapping", m)
    assert code == 1
    assert "line 3: invalid date: 2024-03-02" in err
    assert expenses(db) == []


def test_invalid_mapping_file(tmp_path):
    db = tmp_path / "db.json"
    c, m = files(tmp_path, "a\n", mapping={"columns": {"amount": "Amount"}})
    code, _, err = run(db, "import", "--csv", c, "--mapping", m)
    assert code == 1
    assert "error: invalid mapping file" in err
