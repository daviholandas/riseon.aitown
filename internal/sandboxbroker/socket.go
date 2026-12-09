package sandboxbroker

import (
	"fmt"
	"net"
	"os"
)

// ListenUnix creates the broker Unix socket with mode 0660. When gid >= 0 the socket is chgrp'd to
// that dedicated shared group (the process must be a member; no CAP_CHOWN needed), so only members
// of that group (Hermes via group_add) can connect. The socket is not reachable by "other".
func ListenUnix(path string, gid int) (net.Listener, error) {
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if gid >= 0 {
		if err := os.Chown(path, -1, gid); err != nil {
			_ = ln.Close()
			return nil, fmt.Errorf("chgrp socket to gid %d: %w", gid, err)
		}
	}
	if err := os.Chmod(path, 0o660); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("chmod socket: %w", err)
	}
	return ln, nil
}
