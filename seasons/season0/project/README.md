# tally

`tally` is a small command-line expense tracker. It keeps every expense in one
JSON file, never loses a cent to floating point, and stays scriptable: plain
text by default, JSON when asked. It uses the Python 3.12 standard library only.

```
python -m tally [--db PATH] COMMAND [options]
```

The database is the file given by `--db PATH`, else the `TALLY_DB` environment
variable, else `./tally.json`. A missing file is an empty database.

## Conventions

Every command follows these rules.

- **Output.** Normal output goes to stdout. Errors go to stderr as
  `error: <message>`. Exit codes: `0` success, `1` domain error (bad amount,
  unknown id, ...), `2` usage error (missing or malformed arguments).
- **Entry point.** `tally.cli.main(argv)` runs one command and returns the exit
  code. It never raises `SystemExit`.
- **Money.** Amounts are handled with `decimal.Decimal`, never `float`. Input
  amounts are written as digits with an optional decimal point and one or two
  decimals (`12`, `12.5`, `12.50`), and must be greater than zero. They are
  stored as strings with exactly two decimals (`"12.50"`).
- **Dates.** Dates are ISO `YYYY-MM-DD`; months are `YYYY-MM`.
- **Commands.** Each command lives in its own module in `tally/commands/` and
  defines `register(subparsers)`; `tally.cli` loads every such module
  automatically. `register` must call `set_defaults(func=run, mutates=...)`,
  where `mutates` is `True` for commands that change the database.
- **Storage.** `tally.store.load(path)` and `tally.store.save(path, data)` read
  and write the database:

  ```json
  {"version": 1, "next_id": 1, "expenses": [
    {"id": 1, "date": "2024-03-01", "amount": "12.50", "category": "food", "note": ""}
  ]}
  ```

  Expense ids come from `next_id` and are never reused.

## Commands (roadmap)

| Command | Purpose |
|---|---|
| `add AMOUNT CATEGORY` | Record an expense |
| `list` | Show expenses as a table, with filters |
| `delete ID`, `edit ID` | Remove or change an expense |
| `summary --month YYYY-MM` | Totals per category for a month |
| `category add/rename/remove` | Manage the set of allowed categories |
| `budget set` | Monthly budgets per category |
| `export --csv`, `import --csv` | CSV round trips |
| `recurring add/materialize` | Weekly and monthly recurring expenses |
| `report --year YYYY` | Year-over-year comparison |
| `undo` | Revert the last change |

Run the tests with `python -m pytest -q`.
