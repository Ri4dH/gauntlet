"""Command modules.

Every module in this package that defines `register(subparsers)` is loaded
automatically by `tally.cli`. A command's `register` adds its subparser and
calls `set_defaults(func=run, mutates=...)`, where `run(args)` does the work
and `mutates` says whether the command changes the database.
"""
