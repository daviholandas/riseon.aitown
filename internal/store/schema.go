package store

// migrations are the steps of the schema. The version of a database is how many of them it has. A step that was
// released is never changed: add a new one.
var migrations = []string{
	`CREATE TABLE meta (
		name  TEXT PRIMARY KEY,
		value TEXT NOT NULL
	) STRICT;
	CREATE TABLE documents (
		name       TEXT PRIMARY KEY,
		body       BLOB NOT NULL,
		updated_at TEXT NOT NULL
	) STRICT;
	CREATE TABLE tasks (
		task       TEXT PRIMARY KEY,
		body       BLOB NOT NULL,
		updated_at TEXT NOT NULL
	) STRICT;
	CREATE TABLE history (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		at         TEXT NOT NULL,
		task       TEXT NOT NULL,
		actor      TEXT NOT NULL,
		source     TEXT NOT NULL,
		kind       TEXT NOT NULL,
		from_stage TEXT NOT NULL,
		to_stage   TEXT NOT NULL,
		reason     TEXT NOT NULL,
		detail     TEXT CHECK (detail IS NULL OR json_valid(detail))
	) STRICT;
	CREATE INDEX history_task ON history (task, id);
	CREATE TABLE versions (
		task   TEXT NOT NULL,
		number INTEGER NOT NULL,
		at     TEXT NOT NULL,
		actor  TEXT NOT NULL,
		source TEXT NOT NULL,
		digest TEXT NOT NULL,
		title  TEXT NOT NULL,
		body   TEXT NOT NULL,
		PRIMARY KEY (task, number)
	) STRICT;
	CREATE TRIGGER history_no_update BEFORE UPDATE ON history BEGIN SELECT RAISE(ABORT, 'the history is only added to'); END;
	CREATE TRIGGER history_no_delete BEFORE DELETE ON history BEGIN SELECT RAISE(ABORT, 'the history is only added to'); END;
	CREATE TRIGGER versions_no_update BEFORE UPDATE ON versions BEGIN SELECT RAISE(ABORT, 'the history is only added to'); END;
	CREATE TRIGGER versions_no_delete BEFORE DELETE ON versions BEGIN SELECT RAISE(ABORT, 'the history is only added to'); END;`,
}
