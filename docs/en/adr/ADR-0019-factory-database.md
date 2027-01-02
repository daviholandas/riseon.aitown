# ADR-0019 — SQLite database for the factory state

**Status** Accepted.

## Context

The dispatcher used separate JSON files in the `dispatcher-state` volume (`dispatcher.json`, `projects.json`, `agents.json`, `models.json`, `preparations.json`). Each state change rewrote whole files, history was limited to snapshots kept in memory or run traces, and there was no single atomic boundary across tasks, settings and events.

## Decision

- The factory state lives in one SQLite file, `factory.db`, opened with pure Go (`modernc.org/sqlite`, no cgo) with a rollback journal, `synchronous=FULL`, `foreign_keys=1`, `trusted_schema(0)` and file mode `0600`. WAL is not used: the node backup opens the file with the `sqlite3` of the system, and before SQLite 3.51.3 two programs on a WAL database can corrupt it.
- SQLite is used instead of PostgreSQL because the dispatcher is the single writer (under its process lock) and the Bright node should not run or maintain another database server for small factory state.
- `documents` stores factory settings and non-task state (`state`, `projects`, `agents`, `models`, `preparations`); `tasks` stores one JSON row per task (`owner/repo#number`) so a save writes only the rows that changed in one transaction.
- `history` and `versions` are append-only: SQLite triggers refuse `UPDATE` and `DELETE`.
- GitHub remains the source of truth for code, issues, pull requests and CI. The database holds only factory coordination state and never holds credentials or secrets.
- On first start, legacy JSON files are imported once (recorded in `meta.imported` with SHA-256 hashes), copied to `before-database/`, and `dispatcher.json` is replaced with `{"moved_to":"factory.db"}` so a pre-database binary refuses to start on moved state.
- Before a schema migration runs on an existing database, the dispatcher writes a consistent copy to `factory-before-update.db` via `VACUUM INTO`.

## Consequences

- Backups use SQLite's online backup API (`sqlite3 .backup`) and exclude `-wal`, `-shm` and `-journal`; restore drills and node restores fail closed if `dispatcher.json` is the moved notice and `factory.db` is missing, corrupt or lacks `meta.imported`.
- Rollback across the database migration is manual: there is no automatic image or state rollback on Bright, and changes made after the import exist only in `factory.db`.
- Queries stay local to the dispatcher process; external tools and diagnostics should read the database with `mode=ro&immutable=1` on snapshots so they do not create `-wal`/`-shm` files.
