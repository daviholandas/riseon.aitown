package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHostingerClientInspectAndRecreate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/vps/v1/virtual-machines/9001":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       9001,
				"hostname": "hub.example.com",
				"state":    "running",
				"ipv4":     []map[string]string{{"address": "203.0.113.10"}},
				"template": map[string]string{"name": "Ubuntu 24.04"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/vps/v1/virtual-machines/9001/recreate":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewHostingerClient("tok-secret")
	c.BaseURL = srv.URL

	info, err := c.Inspect(context.Background(), "9001")
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if info.IPv4 != "203.0.113.10" || info.Hostname != "hub.example.com" {
		t.Fatalf("unexpected info: %+v", info)
	}

	if err := c.Recreate(context.Background(), RecreateRequest{VPSID: "9001", TemplateID: 1001}); err != nil {
		t.Fatalf("Recreate failed: %v", err)
	}
}

func TestCloudflareClientUpsertForcesDNSOnly(t *testing.T) {
	var createdPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/zones/zone-1/dns_records":
			name := r.URL.Query().Get("name")
			if name == "hub.example.com" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success": true,
					"result": []map[string]any{{
						"id": "rec-1", "type": "A", "name": "hub.example.com", "content": "203.0.113.10", "proxied": false,
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/zones/zone-1/dns_records":
			_ = json.NewDecoder(r.Body).Decode(&createdPayload)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cf := NewCloudflareClient("cf-tok", "zone-1")
	cf.BaseURL = srv.URL

	actions, err := cf.UpsertRecords(context.Background(), []DNSRecord{
		{Type: "A", Name: "hub.example.com", Content: "203.0.113.10", Proxied: true},
		{Type: "A", Name: "headscale.example.com", Content: "203.0.113.10", Proxied: true},
	}, false)
	if err != nil {
		t.Fatalf("UpsertRecords failed: %v", err)
	}
	if len(actions) != 2 || actions[0] != "unchanged:A:hub.example.com" || actions[1] != "created:A:headscale.example.com" {
		t.Fatalf("unexpected actions: %v", actions)
	}
	if proxied, ok := createdPayload["proxied"].(bool); !ok || proxied {
		t.Fatalf("expected proxied=false enforced, got %v", createdPayload["proxied"])
	}
}

func TestHostingerClientListAcceptsBareArrayAndWrappedData(t *testing.T) {
	vm := `{"id":9001,"hostname":"srv1.example.net","state":"running","plan":"KVM 2","cpus":2,"memory":8192,"ipv4":[{"id":1,"address":"203.0.113.10","ptr":null}],"ipv6":null,"template":{"id":1,"name":"Ubuntu 24.04"}}`
	for name, body := range map[string]string{"array": "[" + vm + "]", "wrapped": `{"data":[` + vm + `]}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok-secret" || r.URL.Path != "/api/vps/v1/virtual-machines" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(body))
		}))
		c := NewHostingerClient("tok-secret")
		c.BaseURL = srv.URL
		list, err := c.List(context.Background())
		srv.Close()
		if err != nil || len(list) != 1 {
			t.Fatalf("%s: list=%v err=%v", name, list, err)
		}
		got := list[0]
		if got.ID != "9001" || got.IPv4 != "203.0.113.10" || got.Plan != "KVM 2" || got.CPUs != 2 || got.Memory != 8192 || got.OS != "Ubuntu 24.04" || got.IPv6 != "" {
			t.Fatalf("%s: unexpected VPS %+v", name, got)
		}
	}
}

func TestHostingerClientListReportsRejectedTokensWithoutLeakingThem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Unauthenticated."}`))
	}))
	defer srv.Close()
	c := NewHostingerClient("tok-secret")
	c.BaseURL = srv.URL
	_, err := c.List(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "tok-secret") {
		t.Fatalf("want a 401 error that never contains the token, got %v", err)
	}
	if _, err := NewHostingerClient("").List(context.Background()); err == nil {
		t.Fatal("an empty token must fail before any request")
	}
}
