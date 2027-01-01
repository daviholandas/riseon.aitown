package acp

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// maxLine bounds the parsing of one line of the CLI. A longer line is dropped unread.
const maxLine = 4 << 20

var (
	errConnClosed = errors.New("the connection ended")
	errWrite      = errors.New("write to the CLI failed")
)

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// serverRequest is a request of the CLI: a permission request, a file-system or terminal request.
type serverRequest struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
}

// reply is the answer to a request of the connector.
type reply struct {
	result json.RawMessage
	errRaw json.RawMessage
	closed bool
}

// rpcError is the error the CLI answered to a request.
type rpcError struct {
	Code    int
	Message string
	Data    json.RawMessage
}

func (e *rpcError) Error() string { return "json-rpc error " + strconv.Itoa(e.Code) + ": " + e.Message }

// conn is the JSON-RPC connection to one ACP program. One goroutine reads the lines of the program
// and one answers the requests it sends, so a request handler never holds the updates back.
type conn struct {
	proc       agentrt.Process
	onNotify   func(method string, params json.RawMessage)
	onRequest  func(serverRequest)
	onOversize func()

	writeMu sync.Mutex

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan reply

	requests chan serverRequest
	done     chan struct{}
	once     sync.Once
	wg       sync.WaitGroup
}

func newConn(proc agentrt.Process, onNotify func(string, json.RawMessage), onRequest func(serverRequest), onOversize func()) *conn {
	c := &conn{
		proc:       proc,
		onNotify:   onNotify,
		onRequest:  onRequest,
		onOversize: onOversize,
		pending:    map[int64]chan reply{},
		requests:   make(chan serverRequest, 256),
		done:       make(chan struct{}),
	}
	c.wg.Add(2)
	go c.readLoop()
	go c.requestLoop()
	return c
}

func (c *conn) readLoop() {
	defer c.wg.Done()
	defer c.stop()
	for {
		select {
		case <-c.done:
			return
		case line, ok := <-c.proc.Lines():
			if !ok {
				return
			}
			c.handleLine(line)
		}
	}
}

func (c *conn) requestLoop() {
	defer c.wg.Done()
	for {
		select {
		case <-c.done:
			return
		case req := <-c.requests:
			c.onRequest(req)
		}
	}
}

// handleLine routes one line: an answer, a request of the CLI or a notification. Garbage is ignored,
// so a broken line never stops the run.
func (c *conn) handleLine(line []byte) {
	if len(line) == 0 {
		return
	}
	if len(line) > maxLine {
		c.onOversize()
		return
	}
	var m rpcMessage
	if json.Unmarshal(line, &m) != nil {
		return
	}
	hasID := len(m.ID) > 0 && string(m.ID) != "null"
	switch {
	case m.Method != "" && hasID:
		select {
		case c.requests <- serverRequest{ID: m.ID, Method: m.Method, Params: m.Params}:
		case <-c.done:
		}
	case m.Method != "":
		c.onNotify(m.Method, m.Params)
	case hasID:
		c.deliver(m)
	}
}

func (c *conn) deliver(m rpcMessage) {
	var id int64
	if json.Unmarshal(m.ID, &id) != nil {
		return
	}
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- reply{result: m.Result, errRaw: m.Error}:
	default:
	}
}

// stop ends the connection and releases every pending call.
func (c *conn) stop() {
	c.once.Do(func() {
		close(c.done)
		c.mu.Lock()
		for id, ch := range c.pending {
			delete(c.pending, id)
			ch <- reply{closed: true}
		}
		c.mu.Unlock()
	})
}

// close ends the connection and waits for both loops.
func (c *conn) close() {
	c.stop()
	c.wg.Wait()
}

// request sends a request and returns the function that waits for its answer, so a turn can send
// session/prompt now and read its stop reason later.
func (c *conn) request(method string, params any) (func(context.Context) (json.RawMessage, error), error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan reply, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err == nil {
		err = c.write(data)
	}
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}
	wait := func(ctx context.Context) (json.RawMessage, error) {
		defer func() {
			c.mu.Lock()
			delete(c.pending, id)
			c.mu.Unlock()
		}()
		select {
		case r := <-ch:
			if r.closed {
				return nil, errConnClosed
			}
			if len(r.errRaw) > 0 && string(r.errRaw) != "null" {
				return nil, parseRPCError(r.errRaw)
			}
			return r.result, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return wait, nil
}

// call sends a request and waits for its answer.
func (c *conn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	wait, err := c.request(method, params)
	if err != nil {
		return nil, err
	}
	return wait(ctx)
}

// notify sends a notification of the connector.
func (c *conn) notify(method string, params any) error {
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		return err
	}
	return c.write(data)
}

// reply answers a request of the CLI.
func (c *conn) reply(id json.RawMessage, result any) {
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if err == nil {
		_ = c.write(data)
	}
}

// replyError answers a request of the CLI with an error, so nothing waits for an answer that never
// comes.
func (c *conn) replyError(id json.RawMessage, code int, message string) {
	data, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": code, "message": message},
	})
	if err == nil {
		_ = c.write(data)
	}
}

func (c *conn) write(data []byte) error {
	select {
	case <-c.done:
		return errConnClosed
	default:
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.proc.WriteLine(data); err != nil {
		return errWrite
	}
	return nil
}

func parseRPCError(raw json.RawMessage) error {
	var e struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return &rpcError{Message: truncate(string(raw), 256)}
	}
	return &rpcError{Code: e.Code, Message: e.Message, Data: e.Data}
}
