import contextlib
import io
import json
import os

import subprocess
import sys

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


def test_temp_file_is_in_the_same_directory(tmp_path, monkeypatch):
    db = tmp_path / "sub" / "db.json"
    db.parent.mkdir()
    seen = []
    real = os.replace

    def spy(src, dst):
        seen.append((os.path.dirname(os.path.abspath(src)), os.path.abspath(dst)))
        return real(src, dst)

    monkeypatch.setattr(os, "replace", spy)
    store.save(str(db), {"version": 2, "next_id": 1, "expenses": []})
    assert seen == [(str(db.parent), str(db))]


def test_lock_removed_when_command_fails(tmp_path):
    db = tmp_path / "db.json"
    assert run(db, "delete", "5")[0] == 1
    assert not (tmp_path / "db.json.lock").exists()


def test_failed_dump_leaves_original(tmp_path, monkeypatch):
    db = tmp_path / "db.json"
    run(db, "add", "1", "a", "--date", "2024-03-01")
    before = db.read_bytes()

    class Unserializable:
        pass

    try:
        store.save(str(db), {"version": 2, "next_id": 2, "expenses": [Unserializable()]})
    except TypeError:
        pass
    assert db.read_bytes() == before
    assert sorted(p.name for p in tmp_path.iterdir()) == ["db.json"]


def test_concurrent_writers_lose_nothing(tmp_path):
    db = tmp_path / "db.json"
    env = dict(os.environ, PYTHONIOENCODING="utf-8")
    procs = [subprocess.Popen([sys.executable, "-m", "tally", "--db", str(db), "add", "1", f"c{i}", "--date", "2024-03-01"],
                              cwd=tmp_path, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
             for i in range(6)]
    codes = [p.wait(timeout=60) for p in procs]
    ok = codes.count(0)
    assert ok >= 1
    data = json.loads(db.read_text(encoding="utf-8"))
    assert len(data["expenses"]) == ok
    assert len({e["id"] for e in data["expenses"]}) == ok
