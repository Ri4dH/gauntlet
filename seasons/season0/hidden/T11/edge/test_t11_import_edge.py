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


def write_bytes(tmp_path, data):
    path = tmp_path / "in.csv"
    path.write_bytes(data)
    return path


def test_byte_order_mark_is_ignored(tmp_path):
    db = tmp_path / "db.json"
    path = write_bytes(tmp_path, "﻿date,amount,category\r\n2024-03-01,1,a\r\n".encode("utf-8"))
    code, _, err = run(db, "import", "--csv", str(path))
    assert code == 0, err
    assert len(expenses(db)) == 1


def test_quoted_fields_with_commas_quotes_and_newlines(tmp_path):
    db = tmp_path / "db.json"
    text = 'date,amount,category,note\n2024-03-01,1,"food, drinks","said ""hi""\nthen left"\n2024-03-02,x,a,\n'
    path = write_bytes(tmp_path, text.encode("utf-8"))
    _, _, err = run(db, "import", "--csv", str(path))
    assert "line 4: invalid amount: x" in err
    good = text.replace("2024-03-02,x,a,\n", "")
    write_bytes(tmp_path, good.encode("utf-8"))
    assert run(db, "import", "--csv", str(path))[0] == 0
    e = expenses(db)[0]
    assert (e["category"], e["note"]) == ("food, drinks", 'said "hi"\nthen left')


def test_header_only_imports_zero(tmp_path):
    db = tmp_path / "db.json"
    path = write_bytes(tmp_path, b"date,amount,category\n")
    assert run(db, "import", "--csv", str(path))[1] == "Imported 0 expenses\n"


def test_blank_lines_skipped_and_whitespace_stripped(tmp_path):
    db = tmp_path / "db.json"
    path = write_bytes(tmp_path, b"date,amount,category\n\n 2024-03-01 , 4.5 ,food\n,,\n")
    assert run(db, "import", "--csv", str(path))[0] == 0
    [e] = expenses(db)
    assert (e["date"], e["amount"]) == ("2024-03-01", "4.50")


def test_three_decimals_and_unicode(tmp_path):
    db = tmp_path / "db.json"
    path = write_bytes(tmp_path, "date,amount,category\n2024-03-01,0.005,café\n".encode("utf-8"))
    _, _, err = run(db, "import", "--csv", str(path))
    assert "line 2: invalid amount: 0.005" in err
    assert expenses(db) == []
