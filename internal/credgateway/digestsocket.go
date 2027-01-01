package credgateway

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"time"
)

// DigestSocketEnv, when set, makes the gateway also listen on that Unix socket. The agent runtime has no
// network on purpose: it reaches the image-digest lookup through this socket, and nothing else is served there.
const DigestSocketEnv = "CREDENTIAL_GATEWAY_DIGEST_SOCKET"

// digestSocketPath is the only path served on the digest socket.
const digestSocketPath = "/image-digest/resolve"

// DigestSocketHandler serves POST /image-digest/resolve with the same handler, limits and validation as the
// main listener. Every other request is 404: no credential route can be reached through this socket.
func (g *Gateway) DigestSocketHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		if r.Method != http.MethodPost || r.URL.Path != digestSocketPath {
			g.reject(w, r, start, "", http.StatusNotFound, "unknown route")
			return
		}
		route := g.digestRoute()
		if route == nil {
			g.reject(w, r, start, "", http.StatusNotFound, "unknown route")
			return
		}
		select {
		case g.sem <- struct{}{}:
			defer func() { <-g.sem }()
		default:
			g.reject(w, r, start, route.Name, http.StatusServiceUnavailable, "too many concurrent requests")
			return
		}
		g.handleImageDigest(w, r, start, route, "/resolve")
	})
}

// digestRoute returns the one route that serves image-digest, or nil when the route table has none. The routes
// map is built once in New and never changes.
func (g *Gateway) digestRoute() *Route {
	for _, r := range g.routes {
		if r.Inject == InjectImageDigest {
			return r
		}
	}
	return nil
}

// ListenDigestSocket creates the Unix socket of the digest endpoint with mode 0660, as the broker does for its
// own socket. A stale socket left by a stopped gateway is removed; a path that exists and is not a socket is
// refused, because unbinding anything else could delete a file the operator still needs.
func ListenDigestSocket(path string) (net.Listener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove the stale socket %s: %w", path, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("chmod socket: %w", err)
	}
	return ln, nil
}
