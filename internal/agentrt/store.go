package agentrt

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

const maxRecordBytes = 2 << 20

// cliBeforePi is the CLI that pi replaced (ADR-0017). Saved state that names it is read as pi.
const cliBeforePi CLI = "omp"

var runIDPattern = regexp.MustCompile(`^[a-z0-9]{26}$`)

type receipt struct {
	State       string      `json:"state"`
	CLI         CLI         `json:"cli"`
	Provider    string      `json:"provider"`
	Model       string      `json:"model"`
	Input       int64       `json:"input_tokens"`
	FreshInput  int64       `json:"fresh_input_tokens"`
	CachedInput int64       `json:"cached_input_tokens"`
	Output      int64       `json:"output_tokens"`
	UsageKnown  bool        `json:"usage_known"`
	Summary     string      `json:"summary"`
	ExitCode    int         `json:"exit_code"`
	FailureKind FailureKind `json:"failure_kind,omitempty"`
	RetryAt     int64       `json:"retry_at,omitempty"`
	StopReason  string      `json:"stop_reason,omitempty"`
}

type storedMessage struct {
	ID    string    `json:"id"`
	From  Author    `json:"from,omitempty"`
	Text  string    `json:"text,omitempty"`
	State Delivery  `json:"state"`
	At    time.Time `json:"at"`
}

type runRecord struct {
	Fingerprint string          `json:"fingerprint"`
	Result      receipt         `json:"result"`
	Messages    []storedMessage `json:"messages,omitempty"`
}

type store struct{ dir string }

func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return &store{dir: dir}, nil
}
func (s *store) path(id string) (string, error) {
	if !runIDPattern.MatchString(id) {
		return "", errors.New("invalid run id")
	}
	return filepath.Join(s.dir, id+".json"), nil
}
func (s *store) save(id string, rec runRecord) error {
	path, err := s.path(id)
	if err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if len(data) > maxRecordBytes {
		return errors.New("run record too large")
	}
	return writeAtomic(s.dir, path, data)
}
func writeAtomic(dir, path string, data []byte) (err error) {
	f, err := os.CreateTemp(dir, ".agentrt-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	if err = f.Chmod(0600); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	name := f.Name()
	if err = f.Close(); err != nil {
		f = nil
		return err
	}
	f = nil
	if err = os.Rename(name, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (s *store) load(id string) (runRecord, error) {
	var rec runRecord
	path, err := s.path(id)
	if err != nil {
		return rec, err
	}
	f, err := os.Open(path)
	if err != nil {
		return rec, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil {
		return rec, err
	}
	if len(data) > maxRecordBytes {
		return rec, errors.New("run record too large")
	}
	if err = json.Unmarshal(data, &rec); err != nil {
		return rec, fmt.Errorf("invalid run record: %w", err)
	}
	// The dispatcher now asks for pi and refuses a receipt that names another agent.
	if rec.Result.CLI == cliBeforePi {
		rec.Result.CLI = Pi
	}
	return rec, nil
}

func (s *store) ids() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && len(name) == 31 && name[26:] == ".json" && runIDPattern.MatchString(name[:26]) {
			ids = append(ids, name[:26])
		}
	}
	return ids, nil
}
