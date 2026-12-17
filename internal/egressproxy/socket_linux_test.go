package egressproxy

import (
	"context"
	"io"
	"net"
	"net/netip"
	"syscall"
	"testing"
)

func assertBoundedSocket(t *testing.T, conn net.Conn) {
	t.Helper()
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range []int{syscall.SO_RCVBUF, syscall.SO_SNDBUF} {
		var size int
		var sockErr error
		if err := raw.Control(func(fd uintptr) { size, sockErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, option) }); err != nil {
			t.Fatal(err)
		}
		if sockErr != nil {
			t.Fatal(sockErr)
		}
		// Linux doubles SO_RCVBUF/SO_SNDBUF for bookkeeping.
		if size <= 0 || size > 2*tcpBufferBytes {
			t.Fatalf("socket option %d = %d, want <= %d", option, size, 2*tcpBufferBytes)
		}
		t.Logf("socket option %d: %d bytes", option, size)
	}
}

func TestTCPBuffersBoundBothProxyLegs(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	acceptErr := make(chan error, 1)
	go func() {
		conn, err := (BoundedListener{Listener: listener}).Accept()
		if err != nil {
			acceptErr <- err
			return
		}
		accepted <- conn
	}()
	px, err := New(baseTestConfig())
	if err != nil {
		t.Fatal(err)
	}
	px.AuditWriter = io.Discard
	px.LookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	px.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
	}
	upstream, err := px.resolveAndDial(context.Background(), "proxy.golang.org", 443, false)
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	assertBoundedSocket(t, upstream)
	select {
	case conn := <-accepted:
		defer conn.Close()
		assertBoundedSocket(t, conn)
	case err := <-acceptErr:
		t.Fatal(err)
	}
}
