package housekeeper

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Defect is the subset of the defect API's Defect view (ADR-0013 §2) the scheduler reads. Unknown fields are ignored.
type Defect struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Status         string `json:"status"`
	Fingerprint    string `json:"fingerprint"`
	Generation     int    `json:"generation"`
	Category       string `json:"category"`
	Lease          *Lease `json:"lease"`
	Handoff        bool   `json:"handoff"`
	Attempts       int    `json:"attempts"`
	AttemptCap     int    `json:"attempt_cap"`
	NextCheckAfter *int64 `json:"next_check_after"`
	Deferred       *struct {
		Reason string `json:"reason"`
		At     int64  `json:"at"`
	} `json:"deferred"`
	ClosureRequest *struct {
		State string `json:"state"`
	} `json:"closure_request"`
	ApplyState string `json:"apply_state"`
}

// Lease is a live defect lease.
type Lease struct {
	RunID     string `json:"run_id"`
	Version   int64  `json:"version"`
	ExpiresAt int64  `json:"expires_at"`
}

// DefectList is the GET /v1/defects body.
type DefectList struct {
	Paused          bool     `json:"paused"`
	SnapshotTakenAt int64    `json:"snapshot_taken_at"`
	Defects         []Defect `json:"defects"`
}

// DefectSource is the scheduler's view of the defect API.
type DefectSource interface {
	// Defects reads the open defects and the pause state.
	Defects(ctx context.Context) (DefectList, error)
	// Defer records why a defect was not worked on (the API's deferral route; it never takes a lease).
	Defer(ctx context.Context, defectID, reason string, nextCheckAfter int64, idempotencyKey string) error
}

// APIClient talks to the defect API with the agent token. The scheduler calls exactly two routes: the read-only
// `GET /v1/defects`, and `POST /v1/defects/{id}/deferral` to record an admission refusal. It never leases, comments,
// hands off or closes.
type APIClient struct {
	base  *url.URL
	token string
	http  *http.Client
}

// NewAPIClient builds a client for baseURL. Redirects are never followed, so the token cannot leave the API host.
func NewAPIClient(baseURL, token string, timeout time.Duration) (*APIClient, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid defect API URL %q", baseURL)
	}
	return &APIClient{
		base:  u,
		token: token,
		http: &http.Client{
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *APIClient) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base.String()+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("defect API %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode defect API response: %w", err)
		}
	}
	return nil
}

// Defects implements DefectSource.
func (c *APIClient) Defects(ctx context.Context) (DefectList, error) {
	var list DefectList
	err := c.do(ctx, http.MethodGet, "/v1/defects", nil, &list)
	return list, err
}

// Defer implements DefectSource.
func (c *APIClient) Defer(ctx context.Context, defectID, reason string, nextCheckAfter int64, idempotencyKey string) error {
	return c.do(ctx, http.MethodPost, "/v1/defects/"+url.PathEscape(defectID)+"/deferral", map[string]any{
		"reason":           reason,
		"next_check_after": nextCheckAfter,
		"idempotency_key":  idempotencyKey,
	}, nil)
}
