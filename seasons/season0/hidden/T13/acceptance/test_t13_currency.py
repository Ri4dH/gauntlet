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


def rates(tmp_path, doc):
    path = tmp_path / "rates.json"
    path.write_text(json.dumps(doc), encoding="utf-8")
    return str(path)


def test_add_with_currency(tmp_path):
    db = tmp_path / "db.json"
    assert run(db, "add", "10", "food", "--date", "2024-03-01", "--currency", "eur")[0] == 0
    assert expenses(db)[0]["currency"] == "EUR"


def test_add_without_currency_has_no_key(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "food", "--date", "2024-03-01")
    assert "currency" not in expenses(db)[0]


def test_invalid_currency(tmp_path):
    db = tmp_path / "db.json"
    for bad in ["EU", "EURO", "E1R"]:
        code, _, err = run(db, "add", "10", "food", "--date", "2024-03-01", "--currency", bad)
        assert code == 1
        assert f"error: invalid currency: {bad}" in err
    assert expenses(db) == []


def test_summary_converts(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "food", "--date", "2024-03-01", "--currency", "EUR")
    run(db, "add", "5", "food", "--date", "2024-03-02")
    run(db, "add", "20", "rent", "--date", "2024-03-03", "--currency", "GBP")
    r = rates(tmp_path, {"base": "USD", "rates": {"EUR": "1.10", "GBP": "1.25"}})
    code, out, err = run(db, "summary", "--month", "2024-03", "--rates", r)
    assert code == 0, err
    assert out == "rent 25.00\nfood 16.00\nTOTAL 41.00\n"


def test_base_currency_expenses_count_at_face_value(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "food", "--date", "2024-03-01", "--currency", "USD")
    r = rates(tmp_path, {"base": "USD", "rates": {}})
    assert run(db, "summary", "--month", "2024-03", "--rates", r)[1] == "food 10.00\nTOTAL 10.00\n"


def test_missing_rate(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "food", "--date", "2024-03-01", "--currency", "JPY")
    r = rates(tmp_path, {"base": "USD", "rates": {"EUR": "1.1"}})
    code, _, err = run(db, "summary", "--month", "2024-03", "--rates", r)
    assert code == 1
    assert "error: no rate for JPY" in err


def test_rates_required_for_foreign_expenses(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "food", "--date", "2024-03-01", "--currency", "EUR")
    code, _, err = run(db, "summary", "--month", "2024-03")
    assert code == 1
    assert "error: --rates is required for foreign currency expenses" in err


def test_invalid_rates_file(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "10", "food", "--date", "2024-03-01")
    path = tmp_path / "bad.json"
    path.write_text("{not json", encoding="utf-8")
    code, _, err = run(db, "summary", "--month", "2024-03", "--rates", str(path))
    assert code == 1
    assert f"error: invalid rates file: {path}" in err
