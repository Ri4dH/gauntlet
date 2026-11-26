import contextlib
import io
import json
import os

import pytest

from tally import store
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


def test_before_is_exclusive(tmp_path):
    db, arc = tmp_path / "db.json", tmp_path / "archive.json"
    run(db, "add", "1", "a", "--date", "2024-01-01")
    run(db, "archive", "--before", "2024-01-01", "--to", str(arc))
    assert len(expenses(db)) == 1


def test_invalid_date(tmp_path):
    db, arc = tmp_path / "db.json", tmp_path / "archive.json"
    code, _, err = run(db, "archive", "--before", "2024-02-30", "--to", str(arc))
    assert code == 1
    assert "error: invalid date" in err


def test_failed_main_save_restores_archive(tmp_path, monkeypatch):
    db, arc = tmp_path / "db.json", tmp_path / "archive.json"
    run(arc, "add", "9", "old", "--date", "2020-01-01")
    run(db, "add", "1", "a", "--date", "2023-01-01")
    archive_before, db_before = arc.read_bytes(), db.read_bytes()
    real_save = store.save

    def flaky_save(path, data):
        if os.path.abspath(path) == os.path.abspath(db):
            raise OSError("disk full")
        return real_save(path, data)

    monkeypatch.setattr(store, "save", flaky_save)
    with pytest.raises(OSError):
        run(db, "archive", "--before", "2024-01-01", "--to", str(arc))
    assert arc.read_bytes() == archive_before
    assert db.read_bytes() == db_before


def test_failed_main_save_removes_new_archive(tmp_path, monkeypatch):
    db, arc = tmp_path / "db.json", tmp_path / "archive.json"
    run(db, "add", "1", "a", "--date", "2023-01-01")
    real_save = store.save

    def flaky_save(path, data):
        if os.path.abspath(path) == os.path.abspath(db):
            raise OSError("disk full")
        return real_save(path, data)

    monkeypatch.setattr(store, "save", flaky_save)
    with pytest.raises(OSError):
        run(db, "archive", "--before", "2024-01-01", "--to", str(arc))
    assert not arc.exists()


def test_fields_kept(tmp_path):
    db, arc = tmp_path / "db.json", tmp_path / "archive.json"
    run(db, "add", "1234.5", "café", "--date", "2023-01-01", "--note", "naïve", "--currency", "EUR")
    run(db, "archive", "--before", "2024-01-01", "--to", str(arc))
    e = expenses(arc)[0]
    assert (e["amount"], e["category"], e["note"], e["currency"]) == ("1234.50", "café", "naïve", "EUR")
