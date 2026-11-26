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


def export_bytes(db, tmp_path):
    path = tmp_path / "out.csv"
    run(db, "export", "--csv", str(path))
    return path.read_bytes()


def test_commas_and_quotes_are_quoted(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "food, drinks", "--date", "2024-03-01", "--note", 'say "cheese"')
    assert export_bytes(db, tmp_path).split(b"\r\n")[1] == b'1,2024-03-01,1.00,"food, drinks","say ""cheese"""'


def test_newlines_in_notes(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--note", "line one\nline two")
    data = export_bytes(db, tmp_path)
    assert data == b'id,date,amount,category,note\r\n1,2024-03-01,1.00,a,"line one\nline two"\r\n'


def test_unicode_without_bom(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "café", "--date", "2024-03-01", "--note", "€ 😀")
    data = export_bytes(db, tmp_path)
    assert not data.startswith(b"\xef\xbb\xbf")
    assert "1,2024-03-01,1.00,café,€ 😀\r\n" in data.decode("utf-8")


def test_empty_database_writes_header_only(tmp_path):
    db = tmp_path / "db.json"
    path = tmp_path / "out.csv"
    code, out, _ = run(db, "export", "--csv", str(path))
    assert code == 0
    assert out == f"Exported 0 expenses to {path}\n"
    assert path.read_bytes() == b"id,date,amount,category,note\r\n"
