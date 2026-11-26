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


def test_half_up_where_float_rounds_down():
    assert format_amount(Decimal("2.675")) == "2.68"
    assert format_amount(Decimal("1.115")) == "1.12"


def test_half_a_cent():
    assert format_amount(Decimal("0.005")) == "0.01"
    assert format_amount(Decimal("0.0049999")) == "0.00"


def test_rounding_carries_into_thousands():
    assert format_amount(Decimal("999.995")) == "1,000.00"


def test_negative_amounts():
    assert format_amount(Decimal("-1234.5")) == "-1,234.50"
    assert format_amount(Decimal("-0.005")) == "-0.01"
    assert format_amount(Decimal("-500")) == "-500.00"
    assert format_amount(Decimal("-123456")) == "-123,456.00"


def test_large_values_keep_precision():
    assert format_amount(Decimal("12345678901234.565")) == "12,345,678,901,234.57"
