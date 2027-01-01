package agenthost

import (
	"encoding/binary"
	"io"
	"os"
	"sync"
)

// inputQueue keeps the protocol reader free to receive kill and MCP messages while stdin is blocked.
type inputQueue struct {
	f      *os.File
	mu     sync.Mutex
	end    int64
	closed bool
	wake   chan struct{}
}

func newInputQueue(dir string, dst io.WriteCloser) (*inputQueue, error) {
	f, e := os.CreateTemp(dir, "stdin-")
	if e != nil {
		return nil, e
	}
	if e = os.Remove(f.Name()); e != nil {
		f.Close()
		return nil, e
	}
	q := &inputQueue{f: f, wake: make(chan struct{}, 1)}
	go q.run(dst)
	return q, nil
}
func (q *inputQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}
func (q *inputQueue) add(s string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	var h [8]byte
	binary.BigEndian.PutUint64(h[:], uint64(len(s)))
	if _, e := q.f.WriteAt(h[:], q.end); e != nil {
		return e
	}
	if _, e := q.f.WriteAt([]byte(s), q.end+8); e != nil {
		return e
	}
	q.end += int64(len(s)) + 8
	q.signal()
	return nil
}
func (q *inputQueue) close() { q.mu.Lock(); q.closed = true; q.mu.Unlock(); q.signal() }
func (q *inputQueue) run(dst io.WriteCloser) {
	defer q.f.Close()
	defer dst.Close()
	var offset int64
	for {
		q.mu.Lock()
		if offset > 0 && offset == q.end && q.f.Truncate(0) == nil {
			offset, q.end = 0, 0
		}
		end, closed := q.end, q.closed
		q.mu.Unlock()
		if offset == end {
			if closed {
				return
			}
			<-q.wake
			continue
		}
		var h [8]byte
		if _, e := q.f.ReadAt(h[:], offset); e != nil {
			return
		}
		n := binary.BigEndian.Uint64(h[:])
		if n > maxLine {
			return
		}
		b := make([]byte, n)
		if _, e := q.f.ReadAt(b, offset+8); e != nil {
			return
		}
		offset += int64(n) + 8
		if _, e := dst.Write(append(b, '\n')); e != nil {
			return
		}
	}
}
