package server

import (
	"errors"
	"sync"

	"github.com/gorilla/websocket"
)

// errNilWriteMutex is returned by a directConn write whose lock was never
// installed. It is deliberately an error and not a bare pass-through: a bare
// write is the defect this type exists to remove, so zero-value misuse must be
// loud rather than silently unlocked (P28-20, spec §5).
var errNilWriteMutex = errors.New("directConn: nil write mutex")

// directConn is a direct agent socket that CARRIES its own write lock.
//
// gorilla's Conn is not safe for concurrent writers: two goroutines writing one
// socket panic the process at flushFrame and take every agent on the hop with
// them (P8-06, P28-09). The previous mechanism resolved a lock from a map keyed
// by agent id at write time (connWriteMu) — and because two live sockets
// per id is a DESIGNED state (update promotion replaces a live agent's conn
// while the old one keeps serving; P28-16 F-2), at least one socket always had
// a closure-lock that differed from the map-lock. Four ownership rules failed
// to close that class because the class is the RESOLUTION, not the ownership.
//
// Here the lock is a field of the socket, installed once at construction and
// never looked up again, so "resolve a lock by agent id" is unrepresentable for
// a direct transport. It generalises what virtualConn already does (it locks
// with its session's mutex and the resolver hands it no external lock).
//
// Contract: every agent-ward write on a direct socket goes through this type
// (WriteJSON / WriteMessage); Close delegates WITHOUT taking the lock, because
// closing a socket whose writer is wedged must never wait for that writer.
type directConn struct {
	ws *websocket.Conn
	mu *sync.Mutex // this socket's only write lock: never shared, never looked up
}

// newDirectConn wraps one upgraded socket with the one lock that will guard it.
// mu must be the instance the arrival path armed before parking in
// forwardArrival (server_ws.go, connWriteLock), so that the pre-registration
// refusal write — which still holds that instance — and every later write on
// the socket are serialised by the SAME mutex, not by two instances that merely
// look alike.
func newDirectConn(ws *websocket.Conn, mu *sync.Mutex) *directConn {
	return &directConn{ws: ws, mu: mu}
}

// WriteJSON serialises a JSON envelope on this socket under its own lock.
func (c *directConn) WriteJSON(v interface{}) error {
	if c.mu == nil {
		return errNilWriteMutex
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ws.WriteJSON(v)
}

// WriteMessage writes one frame on this socket under its own lock.
func (c *directConn) WriteMessage(messageType int, data []byte) error {
	if c.mu == nil {
		return errNilWriteMutex
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ws.WriteMessage(messageType, data)
}

// Close delegates to the socket with NO lock taken. gorilla's Close is safe to
// call concurrently with a writer and must never block behind a writer that is
// stuck mid-frame — closing a wedged socket is the reason Close exists.
func (c *directConn) Close() error {
	return c.ws.Close()
}

// readMessage is the read half, unchanged: exactly one goroutine (the
// handleMessages loop) reads a direct socket, so reads need no lock.
func (c *directConn) readMessage() (int, []byte, error) {
	return c.ws.ReadMessage()
}

// remoteAddr reports the peer address for logging.
func (c *directConn) remoteAddr() string {
	return c.ws.RemoteAddr().String()
}

// Ensure *directConn satisfies Conn at compile time.
var _ Conn = (*directConn)(nil)
