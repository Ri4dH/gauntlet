"""Errors that end a command with a message on stderr."""


class TallyError(Exception):
    """A domain error: printed as `error: <message>`, exit code 1."""

    exit_code = 1


class UsageError(TallyError):
    """A usage error: printed as `error: <message>`, exit code 2."""

    exit_code = 2
