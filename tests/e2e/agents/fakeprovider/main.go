// Command fakeprovider is the only thing an agent CLI talks to in the e2e tests: a scripted model that never calls a
// paid API, and the MCP bridge that stands where agent-host is in the real images.
//
//	fakeprovider serve -listen 127.0.0.1:8080 -script script.json -log requests.jsonl
//	fakeprovider mcp /run/agent/mcp/run.sock
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "fakeprovider:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 2 && args[0] == "mcp":
		return bridge(args[1])
	case len(args) > 0 && args[0] == "serve":
		return serve(args[1:])
	}
	return fmt.Errorf("usage: fakeprovider serve|mcp")
}

// bridge connects the stdio of the CLI to the tool server of the run.
func bridge(socket string) error {
	conn, err := net.Dial("unix", socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	go func() {
		_, _ = io.Copy(conn, os.Stdin)
		_ = conn.(*net.UnixConn).CloseWrite()
	}()
	_, err = io.Copy(os.Stdout, conn)
	return err
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := flags.String("listen", "127.0.0.1:8080", "address")
	scriptPath := flags.String("script", "", "script file")
	logPath := flags.String("log", "", "request log, one JSON object per line")
	if err := flags.Parse(args); err != nil {
		return err
	}
	data, err := os.ReadFile(*scriptPath)
	if err != nil {
		return err
	}
	var script Script
	if err := json.Unmarshal(data, &script); err != nil {
		return err
	}
	logFile, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	// The test waits for this file before it starts the CLI.
	if err := os.WriteFile(*logPath+".ready", nil, 0o644); err != nil {
		return err
	}
	return http.Serve(listener, newModel(script, logFile))
}
