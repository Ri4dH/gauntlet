import contextlib
import io

from tally import store
from tally.cli import main


def run(*args):
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = main(list(args))
    return code, out.getvalue(), err.getvalue()


def test_version():
    code, out, _ = run("--version")
    assert code == 0
    assert out.strip() == "tally 0.1.0"


def test_no_command_is_a_usage_error():
    code, _, err = run()
    assert code == 2
    assert "error:" in err


def test_empty_store_round_trips(tmp_path):
    path = tmp_path / "tally.json"
    data = store.load(path)
    assert data["expenses"] == []
    assert data["next_id"] == 1
    store.save(path, data)
    assert store.load(path) == data
