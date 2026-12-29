package credgateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigDirectOAuthAllowedAndRejected(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "valid.yaml")
	validYAML := `
routes:
  - name: anthropic
    upstream: https://api.anthropic.com
    credential_env: ANTHROPIC_API_KEY
    inject: header
    header: x-api-key
    direct_oauth: true
  - name: google
    upstream: https://generativelanguage.googleapis.com
    credential_env: GOOGLE_API_KEY
    inject: header
    header: x-goog-api-key
    direct_oauth: true
`
	if err := os.WriteFile(validPath, []byte(validYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(validPath, func(string) string { return "" })
	if err != nil {
		t.Fatalf("expected valid direct_oauth config to load, got: %v", err)
	}
	if !cfg.Routes[0].DirectOAuth || !cfg.Routes[1].DirectOAuth {
		t.Fatalf("expected DirectOAuth=true on loaded routes: %+v", cfg.Routes)
	}

	for _, tc := range []struct {
		name string
		yaml string
	}{
		{
			name: "provenance",
			yaml: `
routes:
  - name: firecrawl
    upstream: https://api.firecrawl.dev
    credential_env: FIRECRAWL_API_KEY
    inject: bearer
    direct_oauth: true
    paths: [/v2/search, /v2/scrape]
    provenance:
      record_paths: [/v2/search]
      result_arrays: [web]
      fetch_paths: [/v2/scrape]
      request_fields:
        /v2/search: [query]
        /v2/scrape: [url]
`,
		},
		{
			name: "tailnet",
			yaml: `
routes:
  - name: metrics
    upstream_env: METRICS_UPSTREAM
    credential_env: METRICS_TOKEN
    inject: bearer
    tailnet: true
    direct_oauth: true
`,
		},
		{
			name: "telegram",
			yaml: `
routes:
  - name: telegram
    upstream: https://api.telegram.org
    credential_env: TELEGRAM_BOT_TOKEN
    inject: telegram_path
    direct_oauth: true
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".yaml")
			if err := os.WriteFile(p, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadConfig(p, func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), "direct_oauth") {
				t.Fatalf("expected direct_oauth error for %s, got: %v", tc.name, err)
			}
		})
	}
}

func TestShippedFirecrawlRouteRequiresProvenance(t *testing.T) {
	route := shippedRoute(t, "firecrawl")
	if route.Provenance == nil {
		t.Fatal("the Firecrawl upstream can fetch URLs and requires provenance")
	}
	if len(route.Provenance.RecordPaths) == 0 || len(route.Provenance.FetchPaths) == 0 {
		t.Fatal("provenance must cover search and fetch")
	}
	for _, paths := range route.Provenance.RequestFields {
		for _, field := range paths {
			switch field {
			case "actions", "headers", "scrapeOptions", "webhook", "jsonOptions", "includePaths", "excludePaths", "crawlEntireDomain", "allowExternalLinks":
				t.Errorf("Firecrawl must not accept %q from the caller", field)
			}
		}
	}
}
