package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	switch os.Args[1] {
	case "login":
		return
	case "version":
		fmt.Println("1.0")
		return
	case "hold":
		for {
			time.Sleep(time.Second)
		}
	case "run":
		body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sandbox_run_command","arguments":{"command":"cat /tmp/agentrt-check"}}}`)
		resp, err := http.Post(os.Args[2], "application/json", bytes.NewReader(body))
		if err != nil {
			os.Exit(3)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		var result struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if json.Unmarshal(data, &result) != nil || len(result.Result.Content) == 0 {
			os.Exit(4)
		}
		out, _ := json.Marshal(map[string]string{"value": result.Result.Content[0].Text})
		fmt.Println(string(out))
	}
}
