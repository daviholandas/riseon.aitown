package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const defaultCloudflareBaseURL = "https://api.cloudflare.com/client/v4"

// DNSRecord models a Cloudflare DNS record for Hub & Spoke endpoints.
type DNSRecord struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
}

// CloudflareClient manages DNS-only records used for TLS-ALPN-01 (Headscale) and DNS-01 (cert-manager/Caddy).
type CloudflareClient struct {
	Token      string
	ZoneID     string
	BaseURL    string
	HTTPClient *http.Client
}

// NewCloudflareClient constructs a Cloudflare API v4 client.
func NewCloudflareClient(token, zoneID string) *CloudflareClient {
	return &CloudflareClient{
		Token:      strings.TrimSpace(token),
		ZoneID:     strings.TrimSpace(zoneID),
		BaseURL:    defaultCloudflareBaseURL,
		HTTPClient: &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *CloudflareClient) doJSON(ctx context.Context, method, path string, payload any, out any) error {
	if strings.TrimSpace(c.Token) == "" {
		return errors.New("cloudflare API token is required")
	}
	if strings.TrimSpace(c.ZoneID) == "" {
		return errors.New("cloudflare zone_id is required")
	}
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = defaultCloudflareBaseURL
	}
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal cloudflare payload: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return fmt.Errorf("build cloudflare request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("cloudflare %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("cloudflare %s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode cloudflare response: %w", err)
		}
	}
	return nil
}

// UpsertRecords creates or updates DNS records, forcing Proxied=false (DNS-only) when allowProxied is false.
func (c *CloudflareClient) UpsertRecords(ctx context.Context, records []DNSRecord, allowProxied bool) ([]string, error) {
	var actions []string
	for _, rec := range records {
		rec.Type = strings.ToUpper(strings.TrimSpace(rec.Type))
		rec.Name = strings.TrimSpace(rec.Name)
		rec.Content = strings.TrimSpace(rec.Content)
		if rec.Type == "" || rec.Name == "" || rec.Content == "" {
			return actions, fmt.Errorf("invalid DNS record %+v", rec)
		}
		if !allowProxied {
			rec.Proxied = false
		}
		if rec.TTL <= 0 {
			rec.TTL = 1
		}

		q := fmt.Sprintf("/zones/%s/dns_records?type=%s&name=%s",
			url.PathEscape(c.ZoneID),
			url.QueryEscape(rec.Type),
			url.QueryEscape(rec.Name),
		)
		var listResp struct {
			Success bool        `json:"success"`
			Result  []DNSRecord `json:"result"`
		}
		if err := c.doJSON(ctx, http.MethodGet, q, nil, &listResp); err != nil {
			return actions, err
		}
		payload := map[string]any{
			"type":    rec.Type,
			"name":    rec.Name,
			"content": rec.Content,
			"ttl":     rec.TTL,
			"proxied": rec.Proxied,
		}
		if len(listResp.Result) > 0 {
			existing := listResp.Result[0]
			if existing.Content == rec.Content && existing.Proxied == rec.Proxied {
				actions = append(actions, fmt.Sprintf("unchanged:%s:%s", rec.Type, rec.Name))
				continue
			}
			putPath := fmt.Sprintf("/zones/%s/dns_records/%s", url.PathEscape(c.ZoneID), url.PathEscape(existing.ID))
			if err := c.doJSON(ctx, http.MethodPut, putPath, payload, nil); err != nil {
				return actions, err
			}
			actions = append(actions, fmt.Sprintf("updated:%s:%s", rec.Type, rec.Name))
		} else {
			postPath := fmt.Sprintf("/zones/%s/dns_records", url.PathEscape(c.ZoneID))
			if err := c.doJSON(ctx, http.MethodPost, postPath, payload, nil); err != nil {
				return actions, err
			}
			actions = append(actions, fmt.Sprintf("created:%s:%s", rec.Type, rec.Name))
		}
	}
	return actions, nil
}
