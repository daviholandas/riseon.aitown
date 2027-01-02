package agentrt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type Config struct {
	StateDir    string
	ProfilesDir string
	Sandboxes   Sandboxes
	Connectors  map[CLI]Connector
	Hosts       map[CLI]Host
	MaxRuns     int
	CLIMaxRuns  map[CLI]int
	// Unapproved CLIs can be signed in to and checked, and take no run. GET /clis shows them as not available,
	// so nothing picks them.
	Unapproved  map[CLI]bool
	Silence     time.Duration
	LoopCount   int
	CancelGrace time.Duration
}

type Runtime struct {
	cfg            Config
	store          *store
	mu             sync.Mutex
	active         map[string]*activeRun
	busy           map[CLI]int
	draining       bool
	recovering     bool
	cleanup        int
	checkBusy      bool
	checkCancel    context.CancelFunc
	checks         map[string]checkRecord
	logins         map[CLI]LoginState
	loginAvailable map[CLI]bool
	loginStop      context.CancelFunc
	wg             sync.WaitGroup
}

type activeRun struct {
	req       runRequest
	record    runRecord
	cancel    context.CancelFunc
	session   Session
	trace     tracePayload
	admission chan struct{}
	admitted  bool
	noRoom    bool
}

type runRequest struct {
	ID             string `json:"id"`
	Role           Role   `json:"role"`
	CLI            CLI    `json:"cli"`
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	TokenLimit     int64  `json:"token_limit"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	MemoryMB       int64  `json:"memory_mb"`
}

type checkRecord struct {
	CLI       CLI       `json:"cli"`
	Version   string    `json:"version"`
	Model     string    `json:"model"`
	CheckedAt time.Time `json:"checked_at"`
	OK        bool      `json:"check_ok"`
	Error     string    `json:"check_error,omitempty"`
}

func New(cfg Config) (*Runtime, error) {
	if cfg.StateDir == "" || cfg.Sandboxes == nil {
		return nil, errors.New("state directory and sandboxes are required")
	}
	if cfg.MaxRuns < 0 {
		return nil, errors.New("max runs cannot be negative")
	}
	for _, n := range cfg.CLIMaxRuns {
		if n < 0 {
			return nil, errors.New("CLI max runs cannot be negative")
		}
	}
	if cfg.Silence <= 0 {
		cfg.Silence = 10 * time.Minute
	}
	if cfg.LoopCount <= 0 {
		cfg.LoopCount = 6
	}
	if cfg.CancelGrace <= 0 {
		cfg.CancelGrace = 5 * time.Second
	}
	s, err := openStore(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	r := &Runtime{cfg: cfg, store: s, active: map[string]*activeRun{}, busy: map[CLI]int{}, checks: map[string]checkRecord{}, logins: map[CLI]LoginState{}, loginAvailable: map[CLI]bool{}}
	if err = r.loadChecks(); err != nil {
		return nil, err
	}
	ids, err := s.ids()
	if err != nil {
		return nil, err
	}
	var pending []string
	for _, id := range ids {
		rec, e := s.load(id)
		if e != nil {
			return nil, e
		}
		if rec.Result.State == "running" || rec.Result.State == "queued" {
			pending = append(pending, id)
		}
	}
	if len(pending) > 0 {
		r.recovering = true
		r.wg.Add(1)
		go r.recoverRuns(pending)
	}
	r.startLogins()
	return r, nil
}

func (r *Runtime) ServeUnix(ctx context.Context, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return errors.New("socket path is not a socket")
		}
		conn, dialErr := net.DialTimeout("unix", path, time.Second)
		if dialErr == nil {
			_ = conn.Close()
			return errors.New("socket path already in use")
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return dialErr
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer l.Close()
	defer os.Remove(path)
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	srv := &http.Server{Handler: r, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	err = srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// sameRequest says whether a record is of this request, also when it was stored before pi replaced omp.
func sameRequest(rec runRecord, req runRequest) bool {
	if rec.Fingerprint == fingerprint(req) {
		return true
	}
	if req.CLI != Pi {
		return false
	}
	req.CLI = cliBeforePi
	return rec.Fingerprint == fingerprint(req)
}

func fingerprint(req runRequest) string {
	b, _ := json.Marshal(req)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
