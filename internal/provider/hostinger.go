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
		detail := strings.TrimSpace(string(raw))
		if len(detail) > 300 {
			detail = detail[:300] + "..."
		}
		return fmt.Errorf("hostinger %s %s: HTTP %d: %s", method, path, resp.StatusCode, detail)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode hostinger response: %w", err)
		}
	}
	return nil
}

// hostingerVM is one virtual machine as the Hostinger VPS API returns it (VirtualMachineResource).
type hostingerVM struct {
	ID       json.Number `json:"id"`
	Hostname string      `json:"hostname"`
	State    string      `json:"state"`
	Plan     string      `json:"plan"`
	CPUs     int         `json:"cpus"`
	Memory   int         `json:"memory"`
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

func (vm hostingerVM) info() VPSInfo {
	info := VPSInfo{ID: vm.ID.String(), Hostname: vm.Hostname, State: vm.State, Plan: vm.Plan, CPUs: vm.CPUs, Memory: vm.Memory}
	if len(vm.IPv4) > 0 {
		info.IPv4 = vm.IPv4[0].Address
	}
	if len(vm.IPv6) > 0 {
		info.IPv6 = vm.IPv6[0].Address
	}
	if vm.Template != nil {
		info.OS = vm.Template.Name
	}
	return info
}

// Inspect returns VM metadata from Hostinger.
func (c *HostingerClient) Inspect(ctx context.Context, vpsID string) (VPSInfo, error) {
	vpsID = strings.TrimSpace(vpsID)
	if vpsID == "" {
		return VPSInfo{}, errors.New("vps id is required")
	}
	var raw hostingerVM
	if err := c.doJSON(ctx, http.MethodGet, "/api/vps/v1/virtual-machines/"+vpsID, nil, &raw); err != nil {
		return VPSInfo{}, err
	}
	return raw.info(), nil
}

// List returns every VPS of the account that owns the token (GET /api/vps/v1/virtual-machines). The API answers with
// a bare array and does not paginate this endpoint; a {"data": [...]} wrapper is accepted too.
func (c *HostingerClient) List(ctx context.Context) ([]VPSInfo, error) {
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, "/api/vps/v1/virtual-machines", nil, &raw); err != nil {
		return nil, err
	}
	var vms []hostingerVM
	trimmed := bytes.TrimSpace(raw)
	switch {
	case bytes.HasPrefix(trimmed, []byte("[")):
		if err := json.Unmarshal(trimmed, &vms); err != nil {
			return nil, fmt.Errorf("decode hostinger VM list: %w", err)
		}
	case bytes.HasPrefix(trimmed, []byte("{")):
		var wrapped struct {
			Data []hostingerVM `json:"data"`
		}
		if err := json.Unmarshal(trimmed, &wrapped); err != nil {
			return nil, fmt.Errorf("decode hostinger VM list: %w", err)
		}
		vms = wrapped.Data
	default:
		return nil, errors.New("decode hostinger VM list: unexpected response shape")
	}
	infos := make([]VPSInfo, 0, len(vms))
	for _, vm := range vms {
		infos = append(infos, vm.info())
	}
	return infos, nil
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
