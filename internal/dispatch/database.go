package dispatch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/daviholandas/riseon.aitown/internal/store"
)

// The documents of the database (internal/store). Each one was a JSON file before.
const (
	stateDocument        = "state" // diskState without the tasks
	projectsDocument     = "projects"
	agentsDocument       = "agents"
	modelsDocument       = "models"
	preparationsDocument = "preparations"
)

const (
	dispatcherFileName = "dispatcher.json"
	// beforeDatabaseDir keeps the files the database was made from.
	beforeDatabaseDir = "before-database"
)

// movedNotice replaces dispatcher.json after the import. A factory from before the database refuses it ("invalid
// dispatcher state") instead of starting with old approvals and budgets, or with none.
var movedNotice = []byte(`{"moved_to":"` + store.FileName + `"}` + "\n")

// stateFiles are the files of the time before the database, with the document each one became.
var stateFiles = []struct{ name, document string }{
	{dispatcherFileName, stateDocument},
	{projectsFileName, projectsDocument},
	{agentsFileName, agentsDocument},
	{modelsFileName, modelsDocument},
	{preparationsFileName, preparationsDocument},
}

// openDatabase opens the database of the factory. The first time, it takes over the JSON files. The caller holds the
// dispatcher lock. Every step can be repeated after a stop: until the import is committed the files are what counts,
// and from then on only the database is.
func openDatabase(dir string) (*store.DB, error) {
	db, err := store.Open(dir)
	if err != nil {
		return nil, err
	}
	imported, done, err := db.Imported()
	if err == nil && !done {
		imported, err = importFiles(dir, db)
	}
	if err == nil {
		err = retireFiles(dir, imported)
	}
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func importFiles(dir string, db *store.DB) (map[string]string, error) {
	files := map[string]string{}
	change := store.Change{Documents: map[string][]byte{}}
	for _, f := range stateFiles {
		raw, err := os.ReadFile(filepath.Join(dir, f.name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("could not read %s: %w", f.name, err)
		}
		document := raw
		switch f.name {
		case dispatcherFileName:
			if bytes.Equal(raw, movedNotice) {
				return nil, fmt.Errorf("%s is missing or empty, and the state of the factory was moved to it; restore it from the backup", store.FileName)
			}
			var data diskState
			if json.Unmarshal(readAsPi(raw), &data) != nil || data.Items == nil || data.Days == nil {
				return nil, errors.New("invalid dispatcher state")
			}
			if document, change.Tasks, err = encodeState(data); err != nil {
				return nil, err
			}
		case projectsFileName:
			_, err = parseProjects(raw)
		case preparationsFileName:
			_, err = parsePreparations(raw)
		}
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		files[f.name] = hex.EncodeToString(sum[:])
		change.Documents[f.document] = document
	}
	if err := db.Import(change, files); err != nil {
		return nil, fmt.Errorf("import the state into the factory database: %w", err)
	}
	slog.Info("dispatcher state imported into the database", "files", len(files), "tasks", len(change.Tasks))
	return files, nil
}

// retireFiles moves the imported files away. A file that is not the one that was imported stops the start: the factory
// cannot know which of the two the owner wants.
func retireFiles(dir string, imported map[string]string) error {
	kept := filepath.Join(dir, beforeDatabaseDir)
	moved := false
	for _, f := range stateFiles {
		path := filepath.Join(dir, f.name)
		raw, err := os.ReadFile(path)
		if f.name == dispatcherFileName && bytes.Equal(raw, movedNotice) {
			continue
		}
		missing := errors.Is(err, os.ErrNotExist)
		if err != nil && !missing {
			return fmt.Errorf("could not read %s: %w", f.name, err)
		}
		if !missing {
			sum := sha256.Sum256(raw)
			if imported[f.name] != hex.EncodeToString(sum[:]) {
				return fmt.Errorf("%s is not the file that was imported into %s; remove it, or remove the database to import it", f.name, store.FileName)
			}
			if err = os.MkdirAll(kept, 0o700); err != nil {
				return err
			}
			if err = writeDurable(filepath.Join(kept, f.name), raw); err != nil {
				return err
			}
		}
		switch {
		case f.name == dispatcherFileName:
			err = writeDurable(path, movedNotice)
		case !missing:
			err = os.Remove(path)
		default:
			continue
		}
		if err != nil {
			return err
		}
		moved = true
	}
	if !moved {
		return nil
	}
	return store.SyncDir(dir)
}

// writeDurable writes a whole private file or leaves what was there.
func writeDurable(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".state-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return store.SyncDir(dir)
}

// encodeState splits the state into the document and one document for each task, so that a save writes only the tasks
// that changed.
func encodeState(data diskState) ([]byte, map[string][]byte, error) {
	tasks := make(map[string][]byte, len(data.Items))
	for task, r := range data.Items {
		raw, err := json.Marshal(r)
		if err != nil {
			return nil, nil, err
		}
		tasks[task] = raw
	}
	data.Items = nil
	document, err := json.Marshal(data)
	return document, tasks, err
}

func saveDocument(db *store.DB, name string, value any, events ...store.Event) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return db.Save(store.Change{Documents: map[string][]byte{name: raw}, Events: events})
}
