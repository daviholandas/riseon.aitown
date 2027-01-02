// Package store keeps the state of the factory in one SQLite file: the tasks, the settings made in the dashboard and
// the history of what changed. Only the dispatcher opens it, and one process at a time (the dispatcher lock).
//
// The tasks and the settings are JSON documents of their owner packages. The store does not read them: it writes the
// ones that changed, and the events of the history, in one transaction.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure Go driver: the dispatcher image is built without cgo
)

const (
	// FileName is the database in the state directory. The backup finds databases by the .db suffix.
	FileName = "factory.db"
	// BeforeUpdateName is the copy made before an update changes the schema.
	BeforeUpdateName = "factory-before-update.db"

	importedKey = "imported"
	timeLayout  = "2006-01-02T15:04:05.000000000Z"
)

var (
	// ErrDamaged means the file is there and cannot be trusted. Nothing is read from it.
	ErrDamaged = errors.New("the factory database is damaged; restore it from the backup")
	// ErrNewer means a newer version of the factory wrote the file.
	ErrNewer = errors.New("the factory database was written by a newer version of the factory")
)

// DB is the open database. It is safe for concurrent use.
type DB struct {
	sql *sql.DB

	mu    sync.Mutex
	saved map[string][sha256.Size]byte // what each row holds, to write only what changed
}

// Event is one line of the history. It is only added: the database refuses a change or a removal.
type Event struct {
	ID   int64     `json:"id"`
	At   time.Time `json:"at"`
	Task string    `json:"task,omitempty"` // "owner/repo#12", or empty for a setting of the factory
	// Actor is who did it: "owner", "factory", "lead", "engineer", "reviewer", "housekeeper" or "github:<login>".
	Actor string `json:"actor"`
	// Source is where it came from: "dashboard", "telegram", "github" or "factory".
	Source string `json:"source"`
	Kind   string `json:"kind"`
	From   string `json:"from,omitempty"` // the stage before, when the stage changed
	To     string `json:"to,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Detail is the rest, as JSON of the kind. It never holds a credential.
	Detail json.RawMessage `json:"detail,omitempty"`
}

// Version is the text of a task as it was when it was seen or edited.
type Version struct {
	Task   string    `json:"task"`
	Number int       `json:"number"`
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Source string    `json:"source"`
	Digest string    `json:"digest"`
	Title  string    `json:"title"`
	Body   string    `json:"body"`
}

// Change is what one save writes, all or nothing.
type Change struct {
	// Documents are the settings and the state that is not of a task, by name.
	Documents map[string][]byte
	// Tasks are all the tasks, by "owner/repo#12". A task that the database has and this does not is removed. Nil
	// leaves the tasks as they are.
	Tasks map[string][]byte
	// Events are added to the history. Versions are added when the text is not the last one kept.
	Events   []Event
	Versions []Version
}

// Open opens the database of a state directory, creates it when it is missing and brings its schema up to date.
func Open(dir string) (*DB, error) {
	path := filepath.Join(dir, FileName)
	// SQLite would create it with the umask of the process.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the factory database: %w", err)
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	// A rollback journal and not WAL: the backup of the node opens the file with the sqlite3 of the system, and before
	// SQLite 3.51.3 two programs on a WAL database can corrupt it. A save takes about 2 ms.
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{
		"_pragma": {"busy_timeout(30000)", "journal_mode(DELETE)", "synchronous(FULL)", "foreign_keys(1)", "trusted_schema(0)"},
		"_txlock": {"immediate"},
	}.Encode()}
	conn, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	d := &DB{sql: conn, saved: map[string][sha256.Size]byte{}}
	if err = d.prepare(dir); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return d, nil
}

func (d *DB) prepare(dir string) error {
	var check string
	if err := d.sql.QueryRow("PRAGMA quick_check(1)").Scan(&check); err != nil {
		if strings.Contains(err.Error(), "SQLITE_BUSY") || strings.Contains(err.Error(), "locked") {
			return fmt.Errorf("open the factory database: %w", err)
		}
		return fmt.Errorf("%w (%v)", ErrDamaged, err)
	}
	if check != "ok" {
		return fmt.Errorf("%w (%s)", ErrDamaged, check)
	}
	if err := d.migrate(dir, migrations); err != nil {
		return err
	}
	return d.each(func(name string, body []byte) { d.saved[name] = sha256.Sum256(body) })
}

// migrate runs the steps the database does not have yet, in one transaction, after keeping a copy of it.
func (d *DB) migrate(dir string, steps []string) error {
	var version int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("%w (%v)", ErrDamaged, err)
	}
	switch {
	case version > len(steps):
		return ErrNewer
	case version == len(steps):
		return nil
	case version > 0:
		if err := d.copyTo(filepath.Join(dir, BeforeUpdateName)); err != nil {
			return fmt.Errorf("copy the factory database before the update: %w", err)
		}
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for i, step := range steps[version:] {
		if _, err = tx.Exec(step); err != nil {
			return fmt.Errorf("update the factory database to version %d: %w", version+i+1, err)
		}
	}
	if _, err = tx.Exec("PRAGMA user_version = " + strconv.Itoa(len(steps))); err != nil {
		return err
	}
	return tx.Commit()
}

// copyTo writes a consistent copy of the database, replacing an older one only when the new one is complete.
func (d *DB) copyTo(path string) error {
	tmp := path + ".part"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := d.sql.Exec("VACUUM INTO ?", tmp); err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err = errors.Join(f.Chmod(0o600), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(path))
}

// SyncDir makes the renames and removals in a directory durable.
func SyncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// Close closes the database.
func (d *DB) Close() error { return d.sql.Close() }

// The names in saved: a document or a task.
func documentRow(name string) string { return "document/" + name }
func taskRow(task string) string     { return "task/" + task }

func (d *DB) each(f func(name string, body []byte)) error {
	rows, err := d.sql.Query("SELECT 'document/' || name, body FROM documents UNION ALL SELECT 'task/' || task, body FROM tasks")
	if err != nil {
		return fmt.Errorf("%w (%v)", ErrDamaged, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var body []byte
		if err = rows.Scan(&name, &body); err != nil {
			return fmt.Errorf("%w (%v)", ErrDamaged, err)
		}
		f(name, body)
	}
	return rows.Err()
}

// Document returns a document, and whether the database has it.
func (d *DB) Document(name string) ([]byte, bool, error) {
	var body []byte
	err := d.sql.QueryRow("SELECT body FROM documents WHERE name = ?", name).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return body, err == nil, err
}

// Tasks returns every task, by "owner/repo#12".
func (d *DB) Tasks() (map[string][]byte, error) {
	tasks := map[string][]byte{}
	err := d.each(func(name string, body []byte) {
		if task, ok := strings.CutPrefix(name, "task/"); ok {
			tasks[task] = body
		}
	})
	return tasks, err
}

// Save writes a change. When it fails nothing of the change was written.
func (d *DB) Save(c Change) error { return d.save(c, nil) }

// Imported returns what MarkImported kept, and whether the first import was done.
func (d *DB) Imported() (map[string]string, bool, error) {
	var raw string
	err := d.sql.QueryRow("SELECT value FROM meta WHERE name = ?", importedKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	files := map[string]string{}
	if err = json.Unmarshal([]byte(raw), &files); err != nil {
		return nil, false, fmt.Errorf("%w (%v)", ErrDamaged, err)
	}
	return files, true, nil
}

// Import is the first save of a database. It also records the files it came from, by name and SHA-256, so that the
// import is done once.
func (d *DB) Import(c Change, files map[string]string) error {
	if files == nil {
		files = map[string]string{}
	}
	raw, err := json.Marshal(files)
	if err != nil {
		return err
	}
	return d.save(c, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO meta (name, value) VALUES (?, ?)", importedKey, string(raw))
		return err
	})
}

func (d *DB) save(c Change, also func(*sql.Tx) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	type row struct {
		sum  [sha256.Size]byte
		gone bool
	}
	rows := map[string]row{}
	now := time.Now().UTC().Format(timeLayout)
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	put := func(name, query, id string, body []byte) error {
		sum := sha256.Sum256(body)
		if old, ok := d.saved[name]; ok && old == sum {
			return nil
		}
		if _, err := tx.Exec(query, id, body, now); err != nil {
			return err
		}
		rows[name] = row{sum: sum}
		return nil
	}
	for name, body := range c.Documents {
		if err = put(documentRow(name), `INSERT INTO documents (name, body, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (name) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at`, name, body); err != nil {
			return err
		}
	}
	for task, body := range c.Tasks {
		if err = put(taskRow(task), `INSERT INTO tasks (task, body, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (task) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at`, task, body); err != nil {
			return err
		}
	}
	if c.Tasks != nil {
		for name := range d.saved {
			task, ok := strings.CutPrefix(name, "task/")
			if _, kept := c.Tasks[task]; !ok || kept {
				continue
			}
			if _, err = tx.Exec("DELETE FROM tasks WHERE task = ?", task); err != nil {
				return err
			}
			rows[name] = row{gone: true}
		}
	}
	for _, e := range c.Events {
		if err = addEvent(tx, e); err != nil {
			return err
		}
	}
	for _, v := range c.Versions {
		if err = addVersion(tx, v); err != nil {
			return err
		}
	}
	if also != nil {
		if err = also(tx); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for name, r := range rows {
		if r.gone {
			delete(d.saved, name)
			continue
		}
		d.saved[name] = r.sum
	}
	return nil
}

func addEvent(tx *sql.Tx, e Event) error {
	if e.Actor == "" || e.Source == "" || e.Kind == "" {
		return errors.New("an event of the history needs an actor, a source and a kind")
	}
	if e.At.IsZero() {
		e.At = time.Now()
	}
	var detail any
	if len(e.Detail) > 0 {
		detail = string(e.Detail)
	}
	_, err := tx.Exec(`INSERT INTO history (at, task, actor, source, kind, from_stage, to_stage, reason, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At.UTC().Format(timeLayout), e.Task, e.Actor, e.Source, e.Kind, e.From, e.To, e.Reason, detail)
	return err
}

func addVersion(tx *sql.Tx, v Version) error {
	var last int
	var digest string
	err := tx.QueryRow("SELECT number, digest FROM versions WHERE task = ? ORDER BY number DESC LIMIT 1", v.Task).Scan(&last, &digest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && digest == v.Digest {
		return nil
	}
	if v.At.IsZero() {
		v.At = time.Now()
	}
	_, err = tx.Exec("INSERT INTO versions (task, number, at, actor, source, digest, title, body) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		v.Task, last+1, v.At.UTC().Format(timeLayout), v.Actor, v.Source, v.Digest, v.Title, v.Body)
	return err
}

// History returns the events of a task, the newest first. An empty task gives those of the settings. Before is the ID
// of the last event already read, or zero for the first page.
func (d *DB) History(ctx context.Context, task string, before int64, limit int) ([]Event, error) {
	if before <= 0 {
		before = 1<<63 - 1
	}
	rows, err := d.sql.QueryContext(ctx, `SELECT id, at, task, actor, source, kind, from_stage, to_stage, reason, detail
		FROM history WHERE task = ? AND id < ? ORDER BY id DESC LIMIT ?`, task, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		var e Event
		var at string
		var detail sql.NullString
		if err = rows.Scan(&e.ID, &at, &e.Task, &e.Actor, &e.Source, &e.Kind, &e.From, &e.To, &e.Reason, &detail); err != nil {
			return nil, err
		}
		if e.At, err = time.Parse(timeLayout, at); err != nil {
			return nil, err
		}
		if detail.Valid {
			e.Detail = json.RawMessage(detail.String)
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// Versions returns the texts kept of a task, the newest first.
func (d *DB) Versions(ctx context.Context, task string, limit int) ([]Version, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT task, number, at, actor, source, digest, title, body
		FROM versions WHERE task = ? ORDER BY number DESC LIMIT ?`, task, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := []Version{}
	for rows.Next() {
		var v Version
		var at string
		if err = rows.Scan(&v.Task, &v.Number, &at, &v.Actor, &v.Source, &v.Digest, &v.Title, &v.Body); err != nil {
			return nil, err
		}
		if v.At, err = time.Parse(timeLayout, at); err != nil {
			return nil, err
		}
		versions = append(versions, v)
	}
	return versions, rows.Err()
}
