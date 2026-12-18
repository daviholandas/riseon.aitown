package housekeeper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sandboxbroker"
)

// Broker is the scheduler's view of the sandbox broker's housekeeper profile.
type Broker interface {
	Status(ctx context.Context) (sandboxbroker.HousekeeperStatus, error)
	Runs(ctx context.Context) ([]sandboxbroker.HousekeeperRun, error)
	Start(ctx context.Context, req sandboxbroker.HousekeeperRunRequest) (sandboxbroker.HousekeeperRun, error)
	Remove(ctx context.Context, runID string) error
}

// BrokerError is a non-2xx answer of the broker.
type BrokerError struct {
	Code    int
	Message string
}

func (e *BrokerError) Error() string { return fmt.Sprintf("broker: HTTP %d: %s", e.Code, e.Message) }

// BrokerClient talks to the housekeeper socket of the sandbox broker.
type BrokerClient struct {
	http *http.Client
}

// NewBrokerClient dials the Unix socket at path.
func NewBrokerClient(socketPath string, timeout time.Duration) *BrokerClient {
	return &BrokerClient{http: &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
			},
		},
	}}
}

func (c *BrokerClient) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://broker"+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return &BrokerError{Code: resp.StatusCode, Message: e.Error}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// Status implements Broker.
func (c *BrokerClient) Status(ctx context.Context) (sandboxbroker.HousekeeperStatus, error) {
	var st sandboxbroker.HousekeeperStatus
	err := c.do(ctx, http.MethodGet, "/v1/housekeeper/status", nil, &st)
	return st, err
}

// Runs implements Broker.
func (c *BrokerClient) Runs(ctx context.Context) ([]sandboxbroker.HousekeeperRun, error) {
	var out struct {
		Runs []sandboxbroker.HousekeeperRun `json:"runs"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/housekeeper/runs", nil, &out)
	return out.Runs, err
}

// Start implements Broker.
func (c *BrokerClient) Start(ctx context.Context, req sandboxbroker.HousekeeperRunRequest) (sandboxbroker.HousekeeperRun, error) {
	var run sandboxbroker.HousekeeperRun
	err := c.do(ctx, http.MethodPost, "/v1/housekeeper/runs", req, &run)
	return run, err
}

// Remove implements Broker.
func (c *BrokerClient) Remove(ctx context.Context, runID string) error {
	return c.do(ctx, http.MethodDelete, "/v1/housekeeper/runs/"+url.PathEscape(runID), nil, nil)
}

func brokerCode(err error) int {
	var be *BrokerError
	if errors.As(err, &be) {
		return be.Code
	}
	return 0
}
