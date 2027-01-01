package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	switch os.Args[1] {
	case "login":
		fmt.Fprintln(os.Stdout, "fake-secret-do-not-forward")
		fmt.Fprintln(os.Stderr, "fake-secret-do-not-forward")
	case "version":
		fmt.Println("fake-agent 1.2.3 fake-secret-do-not-forward")
	case "echo":
		if len(os.Args) > 2 && os.Args[2] != "" {
			b, e := os.ReadFile(os.Args[2])
			if e != nil {
				os.Exit(3)
			}
			fmt.Println(string(b))
		}
		s := bufio.NewScanner(os.Stdin)
		s.Buffer(make([]byte, 65536), 16<<20)
		for s.Scan() {
			fmt.Println(s.Text())
		}
	case "flood":
		fmt.Println(strings.Repeat("z", 1<<20))
		for i := 0; i < 5000; i++ {
			fmt.Println(strconv.Itoa(i))
		}
		fmt.Fprintln(os.Stderr, strings.Repeat("e", 100000))
	case "wait":
		for {
			time.Sleep(time.Second)
		}
	case "escape":
		cmd := exec.Command(os.Args[0], "escaped-child")
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		cmd.Stdin = nil
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if cmd.Start() != nil {
			os.Exit(3)
		}
		fmt.Println(cmd.Process.Pid)
		for {
			time.Sleep(time.Second)
		}
	case "escaped-child":
		signalIgnore()
		for {
			time.Sleep(time.Second)
		}
	case "probe":
		c, e := net.Dial("unix", os.Args[2])
		if e != nil {
			fmt.Println("refused")
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(time.Second))
		_, _ = c.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"probe"}` + "\n"))
		var b [1]byte
		_, e = c.Read(b[:])
		if e != nil {
			fmt.Println("refused")
		} else {
			fmt.Println("accepted")
		}
	case "mcp-stdio":
		stdio(os.Args[2])
	case "mcp-http":
		httpMCP(os.Args[2])
	default:
		os.Exit(2)
	}
}
func stdio(endpoint string) {
	c := exec.Command(os.Getenv("HOST_BINARY"), "mcp", endpoint)
	in, e := c.StdinPipe()
	if e != nil {
		os.Exit(3)
	}
	out, e := c.StdoutPipe()
	if e != nil {
		os.Exit(3)
	}
	if c.Start() != nil {
		os.Exit(3)
	}
	fmt.Fprintln(in, `{"jsonrpc":"2.0","id":1,"method":"slow"}`)
	fmt.Fprintln(in, `{"jsonrpc":"2.0","id":2,"method":"cancel"}`)
	fmt.Fprintln(in, `{"jsonrpc":"2.0","method":"notice"}`)
	s := bufio.NewScanner(out)
	for i := 0; i < 2; i++ {
		if !s.Scan() {
			os.Exit(4)
		}
		fmt.Println(s.Text())
	}
	_ = in.Close()
	_ = c.Process.Kill()
	_ = c.Wait()
}
func httpMCP(endpoint string) {
	ch := make(chan string, 2)
	for _, item := range []struct {
		id     int
		method string
	}{{1, "slow"}, {2, "cancel"}} {
		go func(id int, method string) {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method})
			resp, e := http.Post(endpoint, "application/json", bytes.NewReader(b))
			if e != nil {
				ch <- "error"
				return
			}
			defer resp.Body.Close()
			data, _ := io.ReadAll(resp.Body)
			ch <- string(data)
		}(item.id, item.method)
	}
	for i := 0; i < 2; i++ {
		fmt.Println(<-ch)
	}
}
