// Command mcp-bridge runs inside the CLI container. It speaks MCP over stdio
// (newline-delimited JSON-RPC) and forwards every message to the tool server of
// the driver over HTTP. The CLI container never gets project files or the
// Docker socket: the bridge only relays JSON-RPC.
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

func main() {
	url := os.Getenv("TOOL_SERVER_URL")
	if url == "" {
		fmt.Fprintln(os.Stderr, "mcp-bridge: TOOL_SERVER_URL is required")
		os.Exit(2)
	}
	client := &http.Client{Timeout: 10 * time.Minute}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 1<<20), 64<<20)
	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()

	for in.Scan() {
		line := in.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(line))
		if err != nil {
			fmt.Fprintf(os.Stderr, "mcp-bridge: %v\n", err)
			os.Exit(1)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mcp-bridge: %v\n", err)
			os.Exit(1)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "mcp-bridge: %v\n", err)
			os.Exit(1)
		}
		if resp.StatusCode != http.StatusOK {
			fmt.Fprintf(os.Stderr, "mcp-bridge: tool server answered %d: %s\n", resp.StatusCode, bytes.TrimSpace(body))
			os.Exit(1)
		}
		if len(bytes.TrimSpace(body)) == 0 {
			continue // notification: no answer
		}
		out.Write(body)
		out.WriteByte('\n')
		out.Flush()
	}
}
