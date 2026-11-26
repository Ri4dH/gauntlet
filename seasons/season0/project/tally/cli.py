"""Command-line entry point: global options and the command registry."""

import argparse
import importlib
import os
import pkgutil
import sys

from tally import __version__, commands
from tally.errors import TallyError

DEFAULT_DB = "tally.json"


def build_parser():
    """Build the argument parser, registering every command module."""
    parser = argparse.ArgumentParser(prog="tally", description="A small expense tracker.")
    parser.add_argument("--version", action="version", version=f"tally {__version__}")
    parser.add_argument("--db", metavar="PATH", help="database file (default: $TALLY_DB, then ./tally.json)")
    subparsers = parser.add_subparsers(dest="command", metavar="COMMAND")
    for info in sorted(pkgutil.iter_modules(commands.__path__), key=lambda m: m.name):
        module = importlib.import_module(f"tally.commands.{info.name}")
        register = getattr(module, "register", None)
        if register is not None:
            register(subparsers)
    return parser


def resolve_db(path):
    """Resolve the database path: --db, then $TALLY_DB, then ./tally.json."""
    return path or os.environ.get("TALLY_DB") or DEFAULT_DB


def run_command(args):
    """Run a parsed command. Cross-cutting behavior hooks in here."""
    return args.func(args)


def main(argv=None):
    """Run tally with argv and return the exit code. Never raises SystemExit."""
    if argv is None:
        argv = sys.argv[1:]
    parser = build_parser()
    try:
        args = parser.parse_args(argv)
    except SystemExit as exc:
        return exc.code if isinstance(exc.code, int) else 2
    if getattr(args, "func", None) is None:
        parser.print_usage(sys.stderr)
        print("error: a command is required", file=sys.stderr)
        return 2
    args.db = resolve_db(args.db)
    try:
        code = run_command(args)
    except TallyError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return exc.exit_code
    return 0 if code is None else code
