package egressproxy

import "net"

// tcpBufferBytes bounds each receive/send buffer. Linux accounts up to twice
// this value per buffer, so 64 tunnels with two TCP legs budget about 32 MiB
// for socket buffers, separately from the Go heap. Unbounded TCP autotuning can
// exhaust a small container's memory while its process RSS remains low.
const tcpBufferBytes = 64 * 1024

// BoundedListener caps accepted TCP socket buffers before net/http reads data.
// Upstream connections receive the same limits in resolveAndDial.
type BoundedListener struct {
	net.Listener
}

func (l BoundedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if err := limitTCPBuffers(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func limitTCPBuffers(conn net.Conn) error {
	// Non-TCP connections are used by in-memory test transports.
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return nil
	}
	if err := tcp.SetReadBuffer(tcpBufferBytes); err != nil {
		return err
	}
	return tcp.SetWriteBuffer(tcpBufferBytes)
}
