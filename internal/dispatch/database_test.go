package dispatch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

// testDB opens the database of a state directory, importing the files that are there.
func testDB(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := openDatabase(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// savedState reads again what is saved, without the memory of the running dispatcher.
func savedState(t *testing.T, from *stateFile) diskState {
	t.Helper()
	s := &stateFile{db: from.db}
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	return s.data
}

func writeStateFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

var oldFiles = map[string]string{
	dispatcherFileName: `{"Items":{"octo-org/example#12":{"Head":"abc","Revision":2},"octo-org/example#13":{"Pull":5}},"Days":{"2026-07-01":{"Runs":3,"Tokens":42}},"Housekeeper":{}}`,
	projectsFileName:   `{"version":1,"imported":true,"projects":[{"repo":"octo-org/example","checks":["verify"],"check_app":"github-actions","connected_at":"2026-07-01T00:00:00Z","updated_at":"2026-07-01T00:00:00Z","source":"yaml"}],"updated_at":"2026-07-01T00:00:00Z"}`,
	agentsFileName:     `{"roles":{"engineer":{"version":3}}}`,
}

func checkImported(t *testing.T, dir string) {
	t.Helper()
	s, err := openState(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.close() }()
	if len(s.data.Items) != 2 || s.data.Items["octo-org/example#12"].Revision != 2 || s.data.Items["octo-org/example#13"].Pull != 5 {
		t.Fatalf("tasks = %+v", s.data.Items)
	}
	if s.data.Days["2026-07-01"] != (budget{3, 42}) || s.data.Housekeeper == nil {
		t.Fatalf("state = %+v", s.data)
	}
	if ps, err := openProjectStore(s.db, nil); err != nil || len(ps.list()) != 1 {
		t.Fatalf("projects = %+v, %v", ps, err)
	}
	if st := openAgentStore(s.db); st.data.Roles["engineer"].Version != 3 {
		t.Fatalf("agents = %+v", st.data)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, dispatcherFileName)); err != nil || string(raw) != string(movedNotice) {
		t.Fatalf("%s = %q, %v", dispatcherFileName, raw, err)
	}
	for name, text := range oldFiles {
		if raw, err := os.ReadFile(filepath.Join(dir, beforeDatabaseDir, name)); err != nil || string(raw) != text {
			t.Fatalf("kept %s = %q, %v", name, raw, err)
		}
		if name != dispatcherFileName {
			if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				t.Fatalf("%s was left: %v", name, err)
			}
		}
	}
}

func TestTheFilesAreImportedOnce(t *testing.T) {
	dir := t.TempDir()
	writeStateFiles(t, dir, oldFiles)
	checkImported(t, dir)
	// A change after the import stays: the files are not read again.
	s, err := openState(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.data.Items["octo-org/example#12"].Revision = 9
	delete(s.data.Items, "octo-org/example#13")
	if err = s.save(); err != nil {
		t.Fatal(err)
	}
	if err = s.close(); err != nil {
		t.Fatal(err)
	}
	if s, err = openState(dir); err != nil || len(s.data.Items) != 1 || s.data.Items["octo-org/example#12"].Revision != 9 {
		t.Fatalf("after the restart = %+v, %v", s, err)
	}
	_ = s.close()
}

// The factory can stop between any two steps of the import.
func TestAnInterruptedImportFinishes(t *testing.T) {
	t.Run("before the files were moved", func(t *testing.T) {
		dir := t.TempDir()
		writeStateFiles(t, dir, oldFiles)
		db, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = importFiles(dir, db); err != nil {
			t.Fatal(err)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		checkImported(t, dir)
	})
	t.Run("before anything was imported", func(t *testing.T) {
		dir := t.TempDir()
		writeStateFiles(t, dir, oldFiles)
		if err := os.WriteFile(filepath.Join(dir, store.FileName), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		checkImported(t, dir)
	})
	t.Run("with one file moved", func(t *testing.T) {
		dir := t.TempDir()
		writeStateFiles(t, dir, oldFiles)
		checkImported(t, dir)
		writeStateFiles(t, dir, map[string]string{dispatcherFileName: oldFiles[dispatcherFileName]})
		checkImported(t, dir)
	})
}

func TestTheImportFailsClosed(t *testing.T) {
	refuse := func(t *testing.T, dir, want string) {
		t.Helper()
		if s, err := openState(dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("state = %+v, error = %v", s, err)
		}
	}
	for name, bad := range map[string]string{dispatcherFileName: `{"Items":{}}`, projectsFileName: `{"version":9}`, preparationsFileName: `{`} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeStateFiles(t, dir, oldFiles)
			writeStateFiles(t, dir, map[string]string{name: bad})
			refuse(t, dir, "")
			// Nothing was taken over: with the file repaired the import is whole.
			if name == preparationsFileName {
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			writeStateFiles(t, dir, oldFiles)
			checkImported(t, dir)
		})
	}
	t.Run("the database is gone", func(t *testing.T) {
		dir := t.TempDir()
		writeStateFiles(t, dir, oldFiles)
		checkImported(t, dir)
		for _, name := range []string{store.FileName, store.FileName + "-wal", store.FileName + "-shm"} {
			_ = os.Remove(filepath.Join(dir, name))
		}
		refuse(t, dir, "restore it from the backup")
	})
	t.Run("an old file came back", func(t *testing.T) {
		dir := t.TempDir()
		writeStateFiles(t, dir, oldFiles)
		checkImported(t, dir)
		writeStateFiles(t, dir, map[string]string{projectsFileName: `{"version":1}`})
		refuse(t, dir, "is not the file that was imported")
	})
	t.Run("an older factory", func(t *testing.T) {
		// It refuses a state without "Items" or "Days".
		var data map[string]any
		if err := json.Unmarshal(movedNotice, &data); err != nil || data["Items"] != nil || data["Days"] != nil {
			t.Fatalf("an older factory would start on the moved state: %v, %v", data, err)
		}
	})
}

func TestEventsAreWrittenWithTheChangeTheyTell(t *testing.T) {
	s, err := openState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.close() }()
	s.data.Items["octo-org/example#1"] = &record{Runs: []board.Run{{ID: "r1"}}}
	s.events = append(s.events, store.Event{Task: "octo-org/example#1", Actor: "owner", Source: "dashboard", Kind: "moved", To: "ready"})
	for range 2 { // the second save has nothing new to tell
		if err = s.save(); err != nil {
			t.Fatal(err)
		}
	}
	events, err := s.db.History(context.Background(), "octo-org/example#1", 0, 10)
	if err != nil || len(events) != 1 || events[0].To != "ready" {
		t.Fatalf("history = %+v, %v", events, err)
	}
}

// saveDocumentText puts a document in the database of a running dispatcher, for the next start to read.
func saveDocumentText(t *testing.T, s *Service, name, text string) {
	t.Helper()
	if err := s.state.db.Save(store.Change{Documents: map[string][]byte{name: []byte(text)}}); err != nil {
		t.Fatal(err)
	}
}

// beforeTheDatabase makes a stopped dispatcher look like one from before the database, with these files.
func beforeTheDatabase(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for _, name := range []string{store.FileName, store.FileName + "-wal", store.FileName + "-shm", dispatcherFileName} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	writeStateFiles(t, dir, files)
}

func TestTellTakesTheOriginOfTheRequest(t *testing.T) {
	s := &Service{state: &stateFile{}}
	s.tellLocked(context.Background(), store.Event{Kind: "moved"})
	s.tellLocked(withOrigin(context.Background(), actorOwner, sourceTelegram), store.Event{Kind: "moved", Reason: "faltou o log"})
	got := s.state.events
	if len(got) != 2 || got[0].Actor != actorFactory || got[0].Source != sourceFactory || got[1].Actor != actorOwner || got[1].Source != sourceTelegram || got[1].At.IsZero() || got[1].Reason != "faltou o log" {
		t.Fatalf("events = %+v", got)
	}
}
