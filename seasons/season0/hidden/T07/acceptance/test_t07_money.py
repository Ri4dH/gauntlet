import contextlib
import io
import json
from decimal import Decimal

from tally.cli import main
from tally.money import format_amount


def run(db, *args):
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = main(["--db", str(db), *args])
    return code, out.getvalue(), err.getvalue()


def expenses(db):
    if not db.exists():
        return []
    return json.loads(db.read_text(encoding="utf-8"))["expenses"]


def test_two_decimals():
    assert format_amount(Decimal("5")) == "5.00"
    assert format_amount(Decimal("5.5")) == "5.50"


def test_thousands_separator():
    assert format_amount(Decimal("1234567.89")) == "1,234,567.89"


def test_accepts_strings_and_ints():
    assert format_amount("1234.5") == "1,234.50"
    assert format_amount(1000) == "1,000.00"


def test_rounds_half_up():
    assert format_amount(Decimal("1.005")) == "1.01"
    assert format_amount(Decimal("1.004")) == "1.00"


def test_list_uses_format(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1234.5", "rent", "--date", "2024-03-01")
    assert run(db, "list")[1].splitlines()[1] == "   1  2024-03-01    1,234.50  rent"


def test_summary_uses_format(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "999.99", "rent", "--date", "2024-03-01")
    run(db, "add", "0.01", "rent", "--date", "2024-03-02")
    assert run(db, "summary", "--month", "2024-03")[1] == "rent 1,000.00\nTOTAL 1,000.00\n"


def test_storage_unchanged(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1234.5", "rent", "--date", "2024-03-01")
    assert expenses(db)[0]["amount"] == "1234.50"
