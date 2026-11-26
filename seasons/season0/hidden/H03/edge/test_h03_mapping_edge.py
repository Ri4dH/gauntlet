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


def files(tmp_path, csv_text, mapping):
    c = tmp_path / "bank.csv"
    c.write_text(csv_text, encoding="utf-8")
    m = tmp_path / "map.json"
    m.write_text(json.dumps(mapping), encoding="utf-8")
    return str(c), str(m)


def test_without_negative_convention_signs_are_invalid(tmp_path):
    db = tmp_path / "db.json"
    mapping = {"columns": {"date": "d", "amount": "a", "category": "c"}}
    c, m = files(tmp_path, "d,a,c\n2024-03-01,-5,x\n2024-03-02,5,x\n", mapping)
    code, _, err = run(db, "import", "--csv", c, "--mapping", m)
    assert code == 1
    assert "line 2: invalid amount: -5" in err


def test_three_decimals_rejected_even_when_negative(tmp_path):
    db = tmp_path / "db.json"
    mapping = {"columns": {"date": "d", "amount": "a"}, "negative_is_expense": True, "default_category": "bank"}
    c, m = files(tmp_path, "d,a\n2024-03-01,-0.005\n", mapping)
    _, _, err = run(db, "import", "--csv", c, "--mapping", m)
    assert "line 2: invalid amount: -0.005" in err


def test_missing_mapped_column(tmp_path):
    db = tmp_path / "db.json"
    mapping = {"columns": {"date": "Booking Date", "amount": "Amount"}, "default_category": "bank"}
    c, m = files(tmp_path, "Booking Date,Value\n2024-03-01,-1\n", mapping)
    code, _, err = run(db, "import", "--csv", c, "--mapping", m)
    assert code == 1
    assert "error: missing column: amount" in err


def test_case_insensitive_headers_and_bom(tmp_path):
    db = tmp_path / "db.json"
    mapping = {"columns": {"date": "Booking Date", "amount": "Amount", "note": "Text"},
               "negative_is_expense": True, "default_category": "bank", "date_format": "%Y%m%d"}
    c = tmp_path / "bank.csv"
    c.write_bytes("﻿BOOKING DATE ,amount,text\n20240301,-1.5,Café\n".encode("utf-8"))
    m = tmp_path / "map.json"
    m.write_text(json.dumps(mapping), encoding="utf-8")
    assert run(db, "import", "--csv", str(c), "--mapping", str(m))[0] == 0
    e = expenses(db)[0]
    assert (e["date"], e["amount"], e["note"]) == ("2024-03-01", "1.50", "Café")


def test_missing_category_without_default(tmp_path):
    db = tmp_path / "db.json"
    mapping = {"columns": {"date": "d", "amount": "a", "category": "c"}, "negative_is_expense": True}
    c, m = files(tmp_path, "d,a,c\n2024-03-01,-1,\n", mapping)
    _, _, err = run(db, "import", "--csv", c, "--mapping", m)
    assert "line 2: missing category" in err
