package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// How the broker reports that a sandbox ended: the stable `code` of the 410 answer to exec.
const (
	codeOutOfMemory = "out_of_memory"
	codeExpired     = "expired"
	codeOutOfDisk   = "out_of_disk"
	codeRemoved     = "removed"
	codeUnknown     = "unknown"
)

// goneError is the 410 answer of the broker: the sandbox no longer runs, and code says how it ended.
type goneError struct {
	code     string
	memoryMB int64
}

func (e *goneError) Error() string { return "sandbox ended (" + e.code + ")" }

// statusError is any other non-2xx answer of the broker.
type statusError struct {
	status  int
	message string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("the sandbox broker answered %d: %s", e.status, e.message)
}

// unavailableError is a broker that did not answer at all: no socket, a reset, or a timeout.
type unavailableError struct{ err error }

func (e *unavailableError) Error() string {
	return "the sandbox broker is unreachable: " + e.err.Error()
}
func (e *unavailableError) Unwrap() error { return e.err }

// createRequest is the body of POST /v1/sandboxes.
type createRequest struct {
	TaskID            string `json:"task_id"`
	MemoryMB          int64  `json:"memory_mb,omitempty"`
	TTLSeconds        int    `json:"ttl_seconds,omitempty"`
	WorkspaceReadOnly bool   `json:"workspace_read_only,omitempty"`
}

// sandboxInfo is the answer to a successful create.
type sandboxInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	TaskID    string `json:"task_id"`
	Image     string `json:"image"`
	Runtime   string `json:"runtime"`
	State     string `json:"state"`
	MemoryMB  int64  `json:"memory_mb"`
	ExpiresAt string `json:"expires_at"`
}

// execRequest is the body of POST /v1/sandboxes/{ref}/exec.
type execRequest struct {
	Command        []string          `json:"command"`
	Workdir        string            `json:"workdir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

// execResponse is the answer of a command that ran.
type execResponse struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	TimedOut bool   `json:"timed_out,omitempty"`
}

// brokerClient is the HTTP client of the broker on its Unix socket.
type brokerClient struct {
	socket string
	http   *http.Client
}

func newBrokerClient(socket string) *brokerClient {
	if socket == "" {
		socket = defaultBrokerSocket
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	return &brokerClient{socket: socket, http: &http.Client{Transport: transport}}
}

func (c *brokerClient) create(ctx context.Context, req createRequest) (sandboxInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	var info sandboxInfo
	err := c.do(ctx, http.MethodPost, "/v1/sandboxes", req, &info)
	return info, err
}

func (c *brokerClient) exec(ctx context.Context, ref string, req execRequest) (execResponse, error) {
	var res execResponse
	err := c.do(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(ref)+"/exec", req, &res)
	return res, err
}

func (c *brokerClient) remove(ctx context.Context, ref string) error {
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()
	return c.do(ctx, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(ref), nil, nil)
}

func (c *brokerClient) do(ctx context.Context, method, route string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode the broker request: %w", err)
		}
		if len(data) > maxBrokerBody {
			return fmt.Errorf("the broker request of %d bytes exceeds its limit of %d", len(data), maxBrokerBody)
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://sandbox-broker"+route, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return &unavailableError{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBrokerResponse+1))
	if err != nil {
		return &unavailableError{err: err}
	}
	if len(data) > maxBrokerResponse {
		return fmt.Errorf("the sandbox broker response exceeded its size limit")
	}
	if resp.StatusCode == http.StatusGone {
		var gone struct {
			Code     string `json:"code"`
			MemoryMB int64  `json:"memory_mb"`
		}
		_ = json.Unmarshal(data, &gone)
		if gone.Code == "" {
			gone.Code = codeUnknown
		}
		return &goneError{code: gone.Code, memoryMB: gone.MemoryMB}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var refusal struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &refusal)
		message := refusal.Error
		if message == "" {
			message = strings.TrimSpace(string(data))
		}
		return &statusError{status: resp.StatusCode, message: message}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("invalid sandbox broker response: %w", err)
		}
	}
	return nil
}
