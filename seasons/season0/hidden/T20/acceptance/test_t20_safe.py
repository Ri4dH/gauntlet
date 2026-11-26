import contextlib
import io
import json
import os
import threading
import time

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


def test_no_temp_files_left(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    run(db, "add", "2", "a", "--date", "2024-03-01")
    assert sorted(p.name for p in tmp_path.iterdir()) == ["db.json"]


def test_lock_file_removed_after_command(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    assert not (tmp_path / "db.json.lock").exists()


def test_locked_database_times_out(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    before = db.read_bytes()
    (tmp_path / "db.json.lock").write_text("other")
    start = time.monotonic()
    code, _, err = run(db, "add", "2", "a", "--date", "2024-03-01")
    elapsed = time.monotonic() - start
    assert code == 1
    assert "error: database is locked" in err
    assert 1.5 <= elapsed <= 6
    assert db.read_bytes() == before
    assert (tmp_path / "db.json.lock").exists(), "another process's lock must not be removed"


def test_waits_for_the_lock(tmp_path):
    db = tmp_path / "db.json"
    lock = tmp_path / "db.json.lock"
    lock.write_text("other")
    threading.Timer(0.5, lock.unlink).start()
    code, out, err = run(db, "add", "1", "a", "--date", "2024-03-01")
    assert code == 0, err
    assert out == "Added #1\n"


def test_reads_do_not_need_the_lock(tmp_path):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    (tmp_path / "db.json.lock").write_text("other")
    start = time.monotonic()
    code, _, _ = run(db, "list")
    assert code == 0
    assert time.monotonic() - start < 1


def test_failed_replace_leaves_original(tmp_path, monkeypatch):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    before = db.read_bytes()

    def boom(src, dst):
        raise OSError("disk full")

    monkeypatch.setattr(os, "replace", boom)
    with pytest.raises(OSError):
        store.save(str(db), {"version": 2, "next_id": 9, "expenses": []})
    assert db.read_bytes() == before
    assert sorted(p.name for p in tmp_path.iterdir()) == ["db.json"]
