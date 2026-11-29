package server

import (
	"sync"
)

// writeMuProbe, when non-nil, is called by every agent-ward write path with
// the connection it is about to write and the mutex instance that write will
// take. It is a test seam and nothing else: nil in production, one nil-check
// per write, no behaviour change.
//
// It exists because the defect this seam instruments is *pointer identity* —
// two writers on one socket holding different mutexes — and identity cannot be
// observed from outside the package. With the probe a cell can assert that the
// pong path and an arrival's deliver closure take the SAME instance for the
// same socket, and can therefore be run against the pre-fix tree to prove it
// discriminates (P28-20).
var writeMuProbe func(conn Conn, mu *sync.Mutex)

// writeLockOf reports the mutex a write on conn takes when the transport owns
// its own lock. After P28-20 every Conn owns its lock: a virtualConn uses its
// session's mutex, a directConn the instance it was constructed with. A bare
// *websocket.Conn has none — it is only ever written through one of the two
// wrappers, and reporting nil for it is the honest answer.
func writeLockOf(conn Conn) *sync.Mutex {
	switch c := conn.(type) {
	case *directConn:
		return c.mu
	case *virtualConn:
		if c.session != nil {
			return &c.session.writeMu
		}
	}
	return nil
}
