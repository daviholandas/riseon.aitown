package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const defaultHostingerBaseURL = "https://developers.hostinger.com"

// HostingerClient interacts with Hostinger's VPS API.
type HostingerClient struct {
	Token      string
	BaseURL    string
	HTTPClient *http.Client
}

// NewHostingerClient creates an authenticated Hostinger API client.
func NewHostingerClient(token string) *HostingerClient {
	return &HostingerClient{
		Token:      strings.TrimSpace(token),
		BaseURL:    defaultHostingerBaseURL,
		HTTPClient: &http.Client{Timeout: 30 * time.Second},
	}
}

// Name implements VPSProvider.
func (*HostingerClient) Name() string { return "hostinger" }

func (c *HostingerClient) doJSON(ctx context.Context, method, path string, payload any, out any) error {
	if strings.TrimSpace(c.Token) == "" {
		return errors.New("hostinger API token is required")
	}
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = defaultHostingerBaseURL
	}
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("hostinger %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("hostinger %s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode hostinger response: %w", err)
		}
	}
	return nil
}

// Inspect returns VM metadata from Hostinger.
func (c *HostingerClient) Inspect(ctx context.Context, vpsID string) (VPSInfo, error) {
	vpsID = strings.TrimSpace(vpsID)
	if vpsID == "" {
		return VPSInfo{}, errors.New("vps id is required")
	}
	var raw struct {
		ID       json.Number `json:"id"`
		Hostname string      `json:"hostname"`
		State    string      `json:"state"`
		IPv4     []struct {
			Address string `json:"address"`
		} `json:"ipv4"`
		IPv6 []struct {
			Address string `json:"address"`
		} `json:"ipv6"`
		Template *struct {
			Name string `json:"name"`
		} `json:"template"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/vps/v1/virtual-machines/"+vpsID, nil, &raw); err != nil {
		return VPSInfo{}, err
	}
	info := VPSInfo{
		ID:       raw.ID.String(),
		Hostname: raw.Hostname,
		State:    raw.State,
	}
	if len(raw.IPv4) > 0 {
		info.IPv4 = raw.IPv4[0].Address
	}
	if len(raw.IPv6) > 0 {
		info.IPv6 = raw.IPv6[0].Address
	}
	if raw.Template != nil {
		info.OS = raw.Template.Name
	}
	return info, nil
}

// Recreate triggers a destructive OS reinstall on Hostinger VPS.
func (c *HostingerClient) Recreate(ctx context.Context, req RecreateRequest) error {
	vpsID := strings.TrimSpace(req.VPSID)
	if vpsID == "" {
		return errors.New("vps id is required")
	}
	if req.TemplateID <= 0 {
		return errors.New("template_id must be positive")
	}
	body := map[string]any{
		"template_id": req.TemplateID,
	}
	if req.PostInstallScriptID > 0 {
		body["post_install_script_id"] = req.PostInstallScriptID
	}
	if req.Password != "" {
		body["password"] = req.Password
	}
	return c.doJSON(ctx, http.MethodPost, "/api/vps/v1/virtual-machines/"+vpsID+"/recreate", body, nil)
}
