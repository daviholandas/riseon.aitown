package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func open(t *testing.T, dir string) *DB {
	t.Helper()
	d, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestSaveKeepsDocumentsTasksAndHistory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state with ? and %20")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	d := open(t, dir)
	if info, err := os.Stat(filepath.Join(dir, FileName)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info, err)
	}
	err := d.Save(Change{
		Documents: map[string][]byte{"state": []byte(`{"a":1}`)},
		Tasks:     map[string][]byte{"o/r#1": []byte(`{"n":1}`), "o/r#2": []byte(`{"n":2}`)},
		Events:    []Event{{Task: "o/r#1", Actor: "owner", Source: "dashboard", Kind: "moved", From: "backlog", To: "refining", Detail: []byte(`{"x":1}`)}},
		Versions:  []Version{{Task: "o/r#1", Digest: "a", Title: "T", Body: "B", Actor: "owner", Source: "github"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Only the tasks that are given stay. A nil map leaves them alone, and the same text is one version.
	if err = d.Save(Change{Tasks: map[string][]byte{"o/r#2": []byte(`{"n":3}`)}}); err != nil {
		t.Fatal(err)
	}
	if err = d.Save(Change{Versions: []Version{{Task: "o/r#1", Digest: "a"}, {Task: "o/r#1", Digest: "b", Title: "T2"}},
		Events: []Event{{Task: "o/r#1", Actor: "factory", Source: "factory", Kind: "moved"}}}); err != nil {
		t.Fatal(err)
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	d = open(t, dir)
	tasks, err := d.Tasks()
	if err != nil || len(tasks) != 1 || string(tasks["o/r#2"]) != `{"n":3}` {
		t.Fatalf("tasks = %q, %v", tasks, err)
	}
	if doc, ok, err := d.Document("state"); err != nil || !ok || string(doc) != `{"a":1}` {
		t.Fatalf("document = %q, %v, %v", doc, ok, err)
	}
	if _, ok, err := d.Document("none"); ok || err != nil {
		t.Fatalf("missing document = %v, %v", ok, err)
	}
	events, err := d.History(context.Background(), "o/r#1", 0, 10)
	if err != nil || len(events) != 2 || events[1].To != "refining" || string(events[1].Detail) != `{"x":1}` || events[1].At.IsZero() {
		t.Fatalf("history = %+v, %v", events, err)
	}
	if rest, err := d.History(context.Background(), "o/r#1", events[0].ID, 10); err != nil || len(rest) != 1 || rest[0].ID != events[1].ID {
		t.Fatalf("second page = %+v, %v", rest, err)
	}
	versions, err := d.Versions(context.Background(), "o/r#1", 10)
	if err != nil || len(versions) != 2 || versions[0].Number != 2 || versions[0].Title != "T2" {
		t.Fatalf("versions = %+v, %v", versions, err)
	}
}

func TestAFailedSaveWritesNothing(t *testing.T) {
	d := open(t, t.TempDir())
	bad := Change{Documents: map[string][]byte{"state": []byte("1")}, Tasks: map[string][]byte{"o/r#1": []byte("1")},
		Events: []Event{{Task: "o/r#1", Kind: "moved"}}}
	if d.Save(bad) == nil {
		t.Fatal("an event without an actor was accepted")
	}
	if tasks, err := d.Tasks(); err != nil || len(tasks) != 0 {
		t.Fatalf("tasks = %v, %v", tasks, err)
	}
	// The next save still writes them: a failed save is not remembered as done.
	bad.Events = nil
	if err := d.Save(bad); err != nil {
		t.Fatal(err)
	}
	if tasks, err := d.Tasks(); err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %v, %v", tasks, err)
	}
}

func TestTheHistoryCannotBeChanged(t *testing.T) {
	d := open(t, t.TempDir())
	if err := d.Save(Change{Events: []Event{{Actor: "owner", Source: "dashboard", Kind: "k"}}, Versions: []Version{{Task: "t", Digest: "d"}}}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"UPDATE history SET actor = 'x'", "DELETE FROM history", "UPDATE versions SET body = 'x'", "DELETE FROM versions"} {
		if _, err := d.sql.Exec(query); err == nil || !strings.Contains(err.Error(), "only added to") {
			t.Errorf("%s: %v", query, err)
		}
	}
}

func TestImportHappensOnce(t *testing.T) {
	d := open(t, t.TempDir())
	if _, done, err := d.Imported(); done || err != nil {
		t.Fatalf("imported = %v, %v", done, err)
	}
	if err := d.Import(Change{Documents: map[string][]byte{"a": []byte("1")}}, map[string]string{"a.json": "sum"}); err != nil {
		t.Fatal(err)
	}
	if files, done, err := d.Imported(); !done || err != nil || files["a.json"] != "sum" {
		t.Fatalf("imported = %v, %v, %v", files, done, err)
	}
	if d.Import(Change{Documents: map[string][]byte{"a": []byte("2")}}, nil) == nil {
		t.Fatal("a second import was accepted")
	}
	if doc, _, err := d.Document("a"); err != nil || string(doc) != "1" {
		t.Fatalf("document = %q, %v", doc, err)
	}
}

func TestMigrateKeepsACopyAndIsAllOrNothing(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir)
	if err := d.Save(Change{Documents: map[string][]byte{"a": []byte("1")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, BeforeUpdateName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a new database has a copy: %v", err)
	}
	next := append(append([]string{}, migrations...), "CREATE TABLE extra (x TEXT) STRICT")
	if err := d.migrate(dir, append(next, "not sql")); err == nil {
		t.Fatal("a bad step was accepted")
	}
	if _, err := d.sql.Exec("SELECT * FROM extra"); err == nil {
		t.Fatal("a failed update left a part of it")
	}
	if err := d.migrate(dir, next); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); !errors.Is(err, ErrNewer) {
		t.Fatalf("a newer database opened: %v", err)
	}
	// The copy is the database from before, and it opens.
	old := t.TempDir()
	raw, err := os.ReadFile(filepath.Join(dir, BeforeUpdateName))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(old, FileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if doc, ok, err := open(t, old).Document("a"); !ok || err != nil || string(doc) != "1" {
		t.Fatalf("copy = %q, %v, %v", doc, ok, err)
	}
}

func TestADamagedFileIsRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(strings.Repeat("not a database ", 500)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); !errors.Is(err, ErrDamaged) {
		t.Fatalf("error = %v", err)
	}
}
