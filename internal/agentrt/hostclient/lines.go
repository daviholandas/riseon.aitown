package hostclient

import (
	"encoding/binary"
	"io"
	"os"
	"sync"
)

// lineQueue spools output to an unlinked file so the wire reader can continue serving MCP.
type lineQueue struct {
	file        *os.File
	mu          sync.Mutex
	writeOffset int64
	finished    bool
	changed     chan struct{}
	lines       chan []byte
	dropped     chan struct{}
	dropOnce    sync.Once
}

func newLineQueue() (*lineQueue, error) {
	f, err := os.CreateTemp("", "agent-lines-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, err
	}
	q := &lineQueue{file: f, changed: make(chan struct{}, 1), lines: make(chan []byte), dropped: make(chan struct{})}
	go q.deliver()
	return q, nil
}
func (q *lineQueue) wake() {
	select {
	case q.changed <- struct{}{}:
	default:
	}
}
func (q *lineQueue) add(line []byte) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	var header [8]byte
	binary.BigEndian.PutUint64(header[:], uint64(len(line)))
	if _, err := q.file.WriteAt(header[:], q.writeOffset); err != nil {
		return err
	}
	if _, err := q.file.WriteAt(line, q.writeOffset+8); err != nil {
		return err
	}
	q.writeOffset += 8 + int64(len(line))
	q.wake()
	return nil
}
func (q *lineQueue) finish() { q.mu.Lock(); q.finished = true; q.mu.Unlock(); q.wake() }

// drop discards what nobody read. A killed process may have no reader left.
func (q *lineQueue) drop() { q.dropOnce.Do(func() { close(q.dropped) }) }

func (q *lineQueue) deliver() {
	defer q.file.Close()
	defer close(q.lines)
	var offset int64
	for {
		q.mu.Lock()
		if offset > 0 && offset == q.writeOffset {
			// Everything was delivered: start the file again so that a long run does not fill the disk.
			if q.file.Truncate(0) == nil {
				offset, q.writeOffset = 0, 0
			}
		}
		end, finished := q.writeOffset, q.finished
		q.mu.Unlock()
		if offset == end {
			if finished {
				return
			}
			select {
			case <-q.changed:
			case <-q.dropped:
				return
			}
			continue
		}
		var header [8]byte
		if _, err := q.file.ReadAt(header[:], offset); err != nil {
			return
		}
		n := binary.BigEndian.Uint64(header[:])
		if n > maxWireLine {
			return
		}
		line := make([]byte, n)
		if _, err := q.file.ReadAt(line, offset+8); err != nil && err != io.EOF {
			return
		}
		offset += 8 + int64(n)
		select {
		case q.lines <- line:
		case <-q.dropped:
			return
		}
	}
}
