package sandboxbroker

import "sync"

type Server struct {
	createMu sync.Mutex
}

func (s *Server) createLocked() {
	s.createMu.Lock()
	defer s.createMu.Unlock()
}

func (s *Server) resolveManaged(ref string) bool { return ref != "" }
