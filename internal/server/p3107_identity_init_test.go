package server

// P31-07 — the F6 half: the server's own id is resolved at INIT from the
// persisted store, not synthesised from the host name at READ time.
//
// What was wrong at c525bdd, in two places that had to be fixed together:
//
//	cmd/probe-server/main.go:204   SetServerIdentity("", *serverName)
//	internal/server/forward_policy.go:330-336  id := s.serverID; if id != "" …
//	                                            host,_ := os.Hostname()
//	                                            return "server-" + host
//
// The setter copied the empty string verbatim, so the ONLY id a production
// server ever published was derived from os.Hostname() inside the read path.
// Two consequences, and the cells below are one each:
//
//	TestP3107_ServerIDStableAcrossRestart   the id does not change when the
//	                                        process restarts
//	TestP3107_TwoServersOneHostDiffer       two listeners on one host get
//	                                        different ids
//
// The "restart" in the first cell is a second Server constructed against the
// same document with no shared memory — which is what a restart is, from the
// store's point of view.
//
// A third cell pins the fail-closed shape of the fallback:
//
//	TestP3107_HostnameFallbackOnlyWithoutStore  "server-<hostname>" survives
//	                                            ONLY for a server whose store
//	                                            could not be opened

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// p3107Server builds a server pointed at its own inventory document, with no
// identity set — exactly the state cmd/probe-server used to leave it in.
func p3107Server(t *testing.T, dbPath string) *Server {
	t.Helper()
	t.Setenv("PROBE_SERVERS_DB", dbPath)
	srv := NewServer("", "test-token", "")
	t.Cleanup(srv.registry.Stop)
	return srv
}

// TestP3107_ServerIDStableAcrossRestart proves acceptance 1, first half: the
// id a server publishes is the same before and after a restart.
func TestP3107_ServerIDStableAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "servers.json")

	first := p3107Server(t, db)
	firstID := first.LocalServerID()
	if firstID == "" {
		t.Fatal("LocalServerID returned empty on a reachable store")
	}
	if !strings.HasPrefix(firstID, "srv-") {
		t.Fatalf("id %q is not the opaque srv-<hex> shape the F6 ruling requires", firstID)
	}
	// The wire identity must be that same value — this is the line main.go
	// used to defeat by passing "".
	first.SetServerIdentity(firstID, "unit-a")
	firstPeer := first.peerIdentitySnapshot()
	if firstPeer.ID != firstID {
		t.Fatalf("peer_hello.id = %q, store id = %q — the wire id is not the store id",
			firstPeer.ID, firstID)
	}

	// Restart: a fresh Server over the same document, no shared memory.
	second := p3107Server(t, db)
	secondID := second.LocalServerID()
	if secondID != firstID {
		t.Fatalf("id changed across restart: %q -> %q", firstID, secondID)
	}

	// A third restart, after the first server's own document had been written
	// by its boot, must also agree (idempotent mint, not mint-on-miss).
	third := p3107Server(t, db)
	if got := third.LocalServerID(); got != firstID {
		t.Fatalf("third boot id = %q, want %q", got, firstID)
	}
	t.Logf("F6 GREEN: id %s stable across three boots of %s", firstID, db)
}

// TestP3107_TwoServersOneHostDiffer proves acceptance 1, second half: two
// servers configured with different identities on one host do not collide.
//
// "Configured with different identities" is expressed the only way the code
// allows — different store documents, which is what two listeners on one host
// have. Before the fix both reported "server-" + the same host name.
func TestP3107_TwoServersOneHostDiffer(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()

	a := p3107Server(t, filepath.Join(dirA, "servers.json"))
	aID := a.LocalServerID()
	a.SetServerIdentity(aID, "unit-a")

	b := p3107Server(t, filepath.Join(dirB, "servers.json"))
	bID := b.LocalServerID()
	b.SetServerIdentity(bID, "unit-b")

	if aID == bID {
		t.Fatalf("two servers on one host share id %q", aID)
	}
	if a.peerIdentitySnapshot().ID == b.peerIdentitySnapshot().ID {
		t.Fatalf("two servers advertise the same peer_hello.id: %q",
			a.peerIdentitySnapshot().ID)
	}

	// Prove the negative: the collision that existed before the fix is the one
	// where both ids were the hostname derivation. Neither may equal it.
	host, _ := os.Hostname()
	hostnameID := "server-" + host
	if aID == hostnameID || bID == hostnameID {
		t.Fatalf("an id is still the hostname derivation %q", hostnameID)
	}
	t.Logf("F6 GREEN: one host, two ids: %s / %s (hostname derivation %q unused)",
		aID, bID, hostnameID)
}

// TestP3107_HostnameFallbackOnlyWithoutStore pins the remaining reachable
// path. A server whose store path cannot be opened still publishes
// "server-<hostname>" — that is the documented bootstrap fallback for a bare
// Server literal in a test, and it must be the ONLY way to reach it.
//
// The configured case is the one the two cells above pin: a server with a
// usable store reaches the same symptom only if nobody called
// LocalServerID/ensureServerIdentity, which cmd/probe-server and cmd/probe both
// do at boot.
func TestP3107_HostnameFallbackOnlyWithoutStore(t *testing.T) {
	// No PROBE_SERVERS_DB, and a registry-less server: serversPath() falls back
	// to os.TempDir(), which IS reachable — so this cell needs a path that
	// cannot be written. A directory at the document's own path makes the
	// mint fail closed, and the fallback is then the documented behaviour.
	dir := t.TempDir()
	blocked := filepath.Join(dir, "servers.json")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatalf("block the document path: %v", err)
	}
	t.Setenv("PROBE_SERVERS_DB", blocked)

	srv := NewServer("", "test-token", "")
	t.Cleanup(srv.registry.Stop)

	id := srv.LocalServerID()
	if id != "" {
		t.Fatalf("an unwritable store produced id %q; the mint is not fail-closed", id)
	}
	peer := srv.peerIdentitySnapshot()
	host, _ := os.Hostname()
	if peer.ID != "server-"+host {
		t.Fatalf("fallback id = %q, want %q", peer.ID, "server-"+host)
	}
	t.Logf("fallback reachable ONLY here (no usable store): %q", peer.ID)
}
