// Command proofserver runs in the sidecar container. It is the only network
// neighbour of a CLI container: it answers the model API from a script and
// forwards MCP calls to the tool server of the driver. The CLI container has
// no other route: its network is internal.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

func main() {
	listen := env("LISTEN", ":8080")
	socket := os.Getenv("TOOL_SERVER_SOCKET")
	toolURL := os.Getenv("TOOL_SERVER_URL")
	admin := os.Getenv("ADMIN_TOKEN")
	if admin == "" || (socket == "" && toolURL == "") {
		log.Fatal("ADMIN_TOKEN and one of TOOL_SERVER_SOCKET or TOOL_SERVER_URL are required")
	}
	if socket != "" {
		toolURL = "http://unix/mcp"
	}

	model := fake.New(fake.Scenario{})
	client := &http.Client{Timeout: 15 * time.Minute}
	if socket != "" {
		client.Transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		}
	}

	mux := http.NewServeMux()
	mux.Handle("/v1/", model)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "ok")
	})

	// MCP of the sandbox tools: relayed to the driver, never executed here.
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		model.Record("MCP " + string(body))
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, toolURL, bytes.NewReader(body))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			model.Record("MCP-ERROR " + err.Error())
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		answer, _ := io.ReadAll(resp.Body)
		model.Record(fmt.Sprintf("MCP-RESP %d %s", resp.StatusCode, answer))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(answer)
	})

	mux.HandleFunc("/admin/scenario", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Admin-Token") != admin {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var sc fake.Scenario
		if err := json.NewDecoder(r.Body).Decode(&sc); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		model.SetScenario(sc)
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/admin/state", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Admin-Token") != admin {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(model.State())
	})

	log.Printf("proofserver listening on %s", listen)
	log.Fatal(http.ListenAndServe(listen, mux))
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
