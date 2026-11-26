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


def rates_file(tmp_path, text):
    path = tmp_path / "rates.json"
    path.write_text(text, encoding="utf-8")
    return str(path)


def test_rounding_happens_only_at_output(tmp_path):
    db = tmp_path / "db.json"
    for _ in range(3):
        run(db, "add", "0.05", "tea", "--date", "2024-03-01", "--currency", "EUR")
    r = rates_file(tmp_path, '{"base": "USD", "rates": {"EUR": "1.1"}}')
    # 3 x 0.055 = 0.165 -> 0.17 (rounding each item first would give 0.18)
    assert run(db, "summary", "--month", "2024-03", "--rates", r)[1] == "tea 0.17\nTOTAL 0.17\n"


def test_numeric_rates_are_summed_exactly(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1.5", "a", "--date", "2024-03-01", "--currency", "EUR")
    run(db, "add", "0.01", "b", "--date", "2024-03-01", "--currency", "GBP")
    r = rates_file(tmp_path, '{"base": "USD", "rates": {"EUR": 1.115, "GBP": 0.5}}')
    # a = 1.6725 -> 1.67, b = 0.005 -> 0.01, total = 1.6775 -> 1.68
    assert run(db, "summary", "--month", "2024-03", "--rates", r)[1] == "a 1.67\nb 0.01\nTOTAL 1.68\n"


def test_float_trap_rate(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--currency", "CHF")
    r = rates_file(tmp_path, '{"base": "USD", "rates": {"CHF": 2.675}}')
    assert run(db, "summary", "--month", "2024-03", "--rates", r)[1] == "a 2.68\nTOTAL 2.68\n"


def test_non_positive_or_malformed_rates_rejected(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01", "--currency", "CHF")
    for text in ['{"base": "USD", "rates": {"CHF": "0"}}', '{"base": "USD", "rates": {"CHF": "abc"}}',
                 '{"rates": {"CHF": "1"}}', '{"base": "USD"}']:
        code, _, err = run(db, "summary", "--month", "2024-03", "--rates", rates_file(tmp_path, text))
        assert code == 1, text
        assert "error: invalid rates file" in err


def test_other_months_with_foreign_expenses_do_not_need_rates(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-02-01", "--currency", "EUR")
    run(db, "add", "2", "a", "--date", "2024-03-01")
    assert run(db, "summary", "--month", "2024-03")[1] == "a 2.00\nTOTAL 2.00\n"
