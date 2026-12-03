package server

// P21-04 — the uplink forwarder: how a server actually forwards a client
// upstream.
//
// The relay binary (internal/relay) is one way to carry a client upstream, but
// a server that enforces `relay`/`relay_all` must be able to do it itself: it
// dials its own uplink as a relay client, registers the arriving agent as a
// channel on that link, and carries frames both ways. The wire format is the
// existing relay format — relay_register on control channel 0, channel_open,
// then one framed payload per agent message — so an unmodified upstream
// server registers the forwarded agent as relay/<link id>/<agent name>.
//
// Registration is one frame and one answer (P21-03 discipline): the upstream
// answers a successful relay_register with exactly one peer_hello, and answers
// a refusal with exactly one forward_refused frame before closing. No polling.
//
// The chain is carried in the relay_register metadata and advanced per hop, so
// the receiving server can refuse a cycle without any shared state.

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// forwardRegTimeout bounds the wait for the upstream's answer to a
// registration. Short by design: a forward that cannot start must be refused
// while the client is still connected and answerable.
const forwardRegTimeout = 3 * time.Second

// ForwardMetadata is the relay_register metadata this forwarder sends. Chain
// is the P21-04 addition; the rest is the Phase 4 shape the upstream already
// decodes.
type ForwardMetadata struct {
	ListenAddr string `json:"listen_addr,omitempty"`
	MaxAgents  int    `json:"max_agents,omitempty"`
	Upstream   string `json:"upstream,omitempty"`
	Chain      Chain  `json:"chain,omitempty"`
	// P30-01: the machine this forwarder runs on. Without it the upstream
	// cannot prove that this link and the peer registration from the same box
	// are one node, and the defect P30-01 exists to remove comes straight
	// back — the forwarder link is exactly the second identity.
	HostID string `json:"host_id,omitempty"`
	// P30-11: the SERVER that declared this link. HostID says which box the
	// link runs on; on a box with two listener servers that is not enough to
	// say which of them the link belongs to, and the host-id merge then
	// attributes the :443 server's clients to the :7701 server (measured).
	// This names the declaring server, so the upstream can attribute by name
	// instead of taking the first same-host candidate. Empty = a forwarder
	// too old to declare one (host-id fallback, guarded — see mergeProof).
	ServerID string `json:"server_id,omitempty"`
	// P30-10: the LISTENER this link runs beside — the declaring server's own
	// downstream address. ServerID names a server the upstream may not list
	// yet; this field is the behavioural half, and it is what resolves the
	// measured shape where one box presents two listeners and two links and
	// the links declare nothing else: host_id proves the BOX, the port
	// proves WHICH listener. Deliberately NOT the ListenAddr field above:
	// that one means "this registration serves downstream", and setting it
	// on a link would make the upstream treat the link as owning a port,
	// which is exactly the claim that stops the fold P30-01 exists to make.
	// Empty = a forwarder too old to declare one; mergeProof then refuses
	// an ambiguous host-id merge instead of guessing.
	OwnerListen string `json:"owner_listen,omitempty"`
}

// UplinkForwarder carries agents to one upstream server over one socket.
// Channels are multiplexed on that socket exactly as a relay multiplexes
// downstream agents.
type UplinkForwarder struct {
	upstreamURL string
	token       string
	linkID      string
	// P30-01: the machine this forwarder runs on, declared to the upstream at
	// registration so the link can be proven to belong to a host already
	// listed instead of becoming a second node for one box.
	hostID string
	// P30-11: the server id this link declares as its owner, so a box with
	// more than one listener server attributes the link by name rather than
	// by the first same-host guess.
	serverID string
	// P30-10: the listener this link belongs to, for boxes with more than one
	// listener server. See ForwardMetadata.OwnerListen.
	ownerListen string

	writeMu sync.Mutex // one writer per socket
	// connectMu serializes dial+registration: the conn==nil check and the
	// dial must be one atomic step, or two near-simultaneous forwards dial
	// two sockets and the upstream's second relay_register displaces the
	// session that carries the first forward's channels (measured in the
	// P22-06 batch toggle test: the toggle-off channel_close landed on the
	// wrong session and the row never left the upstream).
	connectMu sync.Mutex
	mu        sync.Mutex
	conn      *websocket.Conn
	magic     byte
	nextCh    uint32
	links     map[uint32]*uplinkChannel // upstream channel -> local deliver + refusal hook
	closed    bool
	onLoss    func() // mirror liveness callback
	// P31-11: control-frame callback + the deny-list snapshot this link pushes
	// at registration. onControl is a plain function so the forwarder keeps no
	// *Server; nil means the caller does not want peer control frames (a
	// forwarder built in a test literal). denyList is read under mu at
	// registration, never consulted on the data path.
	//
	// P31-44: onControl takes this link's OWN id as its first argument, because
	// the receiver has to exclude the arrival link when it re-originates a
	// revocation. The id is passed from here — the one object that knows which
	// socket the frame came off — rather than left for the handler to infer.
	onControl func(linkID string, payload []byte)
	denyList  func() ([]string, bool)
	// P31-45: the identity this link declares on a deny-list sync. It is a
	// function, not a string, for the reason the deny list is: the value is
	// read when the frame is WRITTEN, so a link built before boot resolved
	// this server's name declares the name it holds at send time — the same
	// live read the downstream twin (sendDenyListSync -> ownServerID) does.
	// nil means "no claim": the sync travels with an empty origin, which is
	// the pre-P31-45 shape and reads at the receiver as an unattributable
	// peer frame, so its own-echo guard cannot fire on it.
	origin func() string
	// P30-20: what this link knows about its own upstream, for the server's
	// network view. connectedAt and peer are stamped once at registration and
	// RETAINED when the socket dies — they are the last known facts, which is
	// what a down edge has to name. upstreamErr is the failure that took it
	// down. Guarded by mu, like conn and closed.
	upstreamConnectedAt string
	upstreamPeer        *peerIdentity
	upstreamErr         string
}

// NewUplinkForwarder builds a forwarder for an upstream URL. linkID is this
// hop's identity in the chain. Accepts host:port, ws(s)://host:port, or a full
// /ws URL.
func NewUplinkForwarder(upstreamURL, token, linkID string) *UplinkForwarder {
	var b [1]byte
	rand.Read(b[:])
	return &UplinkForwarder{
		upstreamURL: normalizeUpstreamURL(upstreamURL),
		token:       token,
		linkID:      linkID,
		magic:       0x02 + (b[0] % 0xFD),
		nextCh:      1,
		links:       make(map[uint32]*uplinkChannel),
	}
}

// SetHostID declares the machine this forwarder runs on, sent in the
// registration metadata so the upstream can prove this link belongs to a host
// it already lists rather than drawing it a second time (P30-01).
func (f *UplinkForwarder) SetHostID(hostID string) { f.hostID = hostID }

// SetServerID declares which server this link belongs to, sent in the same
// registration metadata (P30-11). On a box with one listener server the host
// id is enough; with two, the host id cannot say which of them a link speaks
// for, and the upstream's host-id fallback then attributes both links to the
// first node it sees. Naming the server makes the attribution a declaration
// instead of a guess. Empty means "no claim" — a forwarder too old to send
// one, which the upstream handles by its guarded host-id path.
func (f *UplinkForwarder) SetServerID(serverID string) { f.serverID = serverID }

// SetOwnerListen declares the listener this link belongs to (P30-10), sent in
// the same registration metadata. It is the second attribution signal and it
// answers a different question from SetServerID: the server id says WHICH
// SERVER, this says WHICH PORT — and on a box whose two servers are reached by
// port, the port is the part the upstream can check against listeners it can
// already see. Empty means "no claim", handled like an absent ServerID.
func (f *UplinkForwarder) SetOwnerListen(listen string) { f.ownerListen = listen }

// LinkID is this hop's identity as the upstream will record it.
func (f *UplinkForwarder) LinkID() string { return f.linkID }

// selfUplinkReading reports this forwarder's own link for the server's network
// view (P30-20). It is the only object that knows both facts the operator came
// to look at: the URL this process dials, and whether the socket is live right
// now.
//
// The reading is deliberately what the FORWARDER holds and not what the peer
// record says: after a target change or a rename the record is the new
// declaration while this socket is the old link, and a view that renders the
// record would claim a connection this object is not carrying. url is the
// normalised ws URL dialled by connect(); connectedAt and the last peer_hello
// are set at registration and RETAINED when the socket dies, so a dropped link
// stays named with its last known upstream and connect time instead of
// vanishing.
//
// lastErr is the failure that took the link down. close() has no error to
// report, so a deliberate teardown still states why the link is not live: an
// empty reason would render a down edge with nothing to act on, which is the
// half of the P21-03 promise the flag-fed path never had to keep.
func (f *UplinkForwarder) selfUplinkReading() (up bool, connectedAt string, peer *peerIdentity, lastErr, url string) {
	f.mu.Lock()
	conn := f.conn
	closed := f.closed
	url = f.upstreamURL
	connectedAt = f.upstreamConnectedAt
	lastErr = f.upstreamErr
	if f.upstreamPeer != nil {
		p := *f.upstreamPeer
		peer = &p
	}
	f.mu.Unlock()

	switch {
	case conn != nil:
		return true, connectedAt, peer, "", url
	case lastErr != "":
		return false, connectedAt, peer, lastErr, url
	case closed:
		return false, connectedAt, peer, "forward link was closed: no live upstream carries it", url
	default:
		return false, connectedAt, peer, "forward link has no live socket", url
	}
}

// Close tears the uplink down. Every forwarded link reports a stale upstream
// afterwards, which is the truth: there is nothing to write through.
func (f *UplinkForwarder) Close() {
	f.mu.Lock()
	c := f.conn
	f.conn = nil
	f.closed = true
	if f.upstreamErr == "" {
		f.upstreamErr = "forward link was closed: no live upstream carries it"
	}
	f.mu.Unlock()
	if c != nil {
		c.Close()
	}
	if f.onLoss != nil {
		f.onLoss()
	}
}

// SetLossCallback registers a callback fired when the uplink drops, so the
// server can mark mirrored records stale.
func (f *UplinkForwarder) SetLossCallback(fn func()) { f.onLoss = fn }

// SetPeerControlHandler registers the callback for control frames arriving on
// this uplink's channel 0, and the deny-list snapshot this link pushes at
// registration (P31-11). Both are optional: nil keeps the pre-P31-11 behaviour
// of ignoring control frames it does not know.
//
// P31-44: the callback receives this link's id alongside the payload. The
// forwarder is the only object that knows which socket a frame came off, so it
// states the arrival link rather than letting the receiver infer one.
//
// The snapshot is a function rather than a slice so the caller's set stays the
// only copy — a cached list here would be a second deny list, and a second deny
// list is a second opinion.
func (f *UplinkForwarder) SetPeerControlHandler(onControl func(linkID string, payload []byte), denyList func() ([]string, bool)) {
	f.mu.Lock()
	f.onControl = onControl
	f.denyList = denyList
	f.mu.Unlock()
}

// SetOriginSource declares WHERE this link learns the identity it puts in the
// Origin field of a deny-list sync (P31-45).
//
// The downstream twin reads it live at write time — sendDenyListSync calls
// s.ownServerID() for every batch — so this link is given the same accessor,
// not a snapshot of it: a forwarder can be built before the server's boot
// resolved a name, and a string copied at build time would then declare ""
// forever. The value source is the same function the downstream path uses, and
// the field name and JSON tag are the frame's existing ones: this adds no second
// spelling of the concept.
//
// Nothing is authenticated here. Origin is the SELF-DECLARED string the frame
// already carries; an uplink sync is now attributable to the server that sent
// it, not proven to be from it.
func (f *UplinkForwarder) SetOriginSource(origin func() string) {
	f.mu.Lock()
	f.origin = origin
	f.mu.Unlock()
}

// originNow reads the declared identity, or "" when no source was set.
func (f *UplinkForwarder) originNow() string {
	f.mu.Lock()
	fn := f.origin
	f.mu.Unlock()
	if fn == nil {
		return ""
	}
	return strings.TrimSpace(fn())
}

// denyListSnapshot calls the registered snapshot function, if any. ok=false
// means this link must NOT sync (no handler, or a local deny list that cannot
// be read — an unreadable document has no honest snapshot to send).
func (f *UplinkForwarder) denyListSnapshot() ([]string, bool) {
	f.mu.Lock()
	fn := f.denyList
	f.mu.Unlock()
	if fn == nil {
		return nil, false
	}
	return fn()
}

// sendDenyListUpstream pushes the whole deny list on this link, chunked. The
// downstream path's twin is (*Server).sendDenyListSync; the batching rule and
// the frame shape are the same, so a receiver needs one reader for both.
//
// P31-45: the frame carries Origin, set from this server's own identity through
// the same accessor the downstream twin reads (ownServerID), so the receiver's
// own-echo guard can fire on an uplink sync and every entry it applies is
// attributable to the server that originated it. Without it the origin was ""
// and the guard — which drops a frame whose origin equals this server's id —
// could not fire on this path at all. The batching is deliberately untouched:
// Origin is one field, not a change to the frame's size model.
func (f *UplinkForwarder) sendDenyListUpstream(ids []string) {
	batches := (len(ids) + revocationSyncBatch - 1) / revocationSyncBatch
	origin := f.originNow()
	for b := 0; b < batches; b++ {
		lo := b * revocationSyncBatch
		hi := lo + revocationSyncBatch
		if hi > len(ids) {
			hi = len(ids)
		}
		payload, err := json.Marshal(revocationSyncFrame{
			Type:     frameRevocationSync,
			V:        revocationFrameVersion,
			AgentIDs: ids[lo:hi],
			Batch:    b,
			Batches:  batches,
			Origin:   origin,
			At:       time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			log.Printf("[revoke] deny-list sync upstream %s: marshal batch %d: %v", f.linkID, b, err)
			return
		}
		if err := f.sendControlRaw(payload); err != nil {
			log.Printf("[revoke] deny-list sync upstream %s: batch %d/%d not sent: %v", f.linkID, b+1, batches, err)
			return
		}
	}
	log.Printf("[revoke] deny-list synced upstream %s: %d entr(y/ies) in %d batch(es)", f.linkID, len(ids), batches)
}

// SendControl writes one control frame to the upstream on channel 0.
//
// onControl, when non-nil, is registered first so the peer's answer or its own
// frames are handled by the caller that asked to send. The write path is the
// same one channel_open uses (writeMu, makeRelayFrame on channel 0), so this
// cannot interleave with a data frame.
func (f *UplinkForwarder) SendControl(payload []byte, onControl func(linkID string, payload []byte)) error {
	if onControl != nil {
		f.mu.Lock()
		f.onControl = onControl
		f.mu.Unlock()
	}
	return f.sendControlRaw(payload)
}

// sendControlRaw is the write half; callers hold no lock.
func (f *UplinkForwarder) sendControlRaw(payload []byte) error {
	f.mu.Lock()
	c := f.conn
	closed := f.closed
	f.mu.Unlock()
	if c == nil {
		if closed {
			return fmt.Errorf("link %s is closed: no live upstream carries control frames", f.linkID)
		}
		return fmt.Errorf("link %s has no live upstream", f.linkID)
	}
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	return c.WriteMessage(websocket.BinaryMessage, makeRelayFrame(f.magic, 0, payload))
}

// normalizeUpstreamURL turns a configured address into a dialable ws URL.
func normalizeUpstreamURL(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if !strings.HasPrefix(v, "ws://") && !strings.HasPrefix(v, "wss://") {
		v = "ws://" + strings.TrimPrefix(strings.TrimPrefix(v, "http://"), "https://")
	}
	u, err := url.Parse(v)
	if err != nil {
		return v
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/ws"
	}
	return u.String()
}

// connect dials the upstream and completes registration for the given chain.
// The chain is sent in the registration, not per agent: one link, one path.
// The whole check-and-dial runs under connectMu so concurrent forwards share
// one socket instead of racing into two registrations.
func (f *UplinkForwarder) connect(chain Chain) error {
	f.connectMu.Lock()
	defer f.connectMu.Unlock()
	f.mu.Lock()
	conn := f.conn
	closed := f.closed
	f.mu.Unlock()
	if conn != nil || closed {
		return nil
	}

	headers := map[string][]string{}
	if f.token != "" {
		headers["Authorization"] = []string{"Bearer " + f.token}
	}
	dialer := *websocket.DefaultDialer
	c, _, err := dialer.Dial(f.upstreamURL, headers)
	if err != nil {
		return fmt.Errorf("forward: dial upstream %s: %w", f.upstreamURL, err)
	}

	reg := map[string]interface{}{
		"type":     "relay_register",
		"relay_id": f.linkID,
		// P31-21 (F5): no "token" key. The Bearer header set above is the
		// credential and the thing the upstream admits on; a body copy only
		// added a plaintext credential to a ws:// frame.
		"metadata": ForwardMetadata{Upstream: f.upstreamURL, Chain: chain, HostID: f.hostID, ServerID: f.serverID, OwnerListen: f.ownerListen},
	}
	payload, err := json.Marshal(reg)
	if err != nil {
		c.Close()
		return fmt.Errorf("forward: marshal registration: %w", err)
	}
	if err := c.WriteMessage(websocket.BinaryMessage, makeRelayFrame(f.magic, 0, payload)); err != nil {
		c.Close()
		return fmt.Errorf("forward: send registration: %w", err)
	}

	// Exactly one answer: peer_hello on success, forward_refused on refusal.
	c.SetReadDeadline(time.Now().Add(forwardRegTimeout))
	_, data, err := c.ReadMessage()
	c.SetReadDeadline(time.Time{})
	if err != nil {
		c.Close()
		return fmt.Errorf("forward: no answer to registration from %s: %w", f.upstreamURL, err)
	}
	_, chanID, body, ferr := parseRelayFrame(data)
	if ferr != nil {
		c.Close()
		return fmt.Errorf("forward: registration answer unparseable: %w", ferr)
	}
	// The upstream's answer is its peer_hello on success. Parse it for the
	// identity the network view publishes (P30-20): the upstream names itself
	// here, and that name is what its own topology will show on the other end.
	var hello *peerIdentity
	var ctrl struct {
		Type   string `json:"type"`
		Code   string `json:"code"`
		Reason string `json:"reason"`
		Peer   *peerIdentity `json:"peer"`
	}
	if err := json.Unmarshal(body, &ctrl); err != nil || chanID != 0 {
		c.Close()
		return fmt.Errorf("forward: registration answer from %s is not a control frame", f.upstreamURL)
	}
	switch ctrl.Type {
	case "peer_hello":
		// accepted
		hello = ctrl.Peer
	case "forward_refused":
		c.Close()
		return &ForwardRefusalError{Code: ctrl.Code, Reason: ctrl.Reason}
	default:
		c.Close()
		return &ForwardRefusalError{
			Code:   RefusalPolicyDenied,
			Reason: fmt.Sprintf("upstream %s answered registration with %q", f.upstreamURL, ctrl.Type),
		}
	}

	f.mu.Lock()
	f.conn = c
	f.closed = false
	f.upstreamErr = ""
	f.upstreamConnectedAt = time.Now().UTC().Format(time.RFC3339Nano)
	f.upstreamPeer = hello
	onCtrl := f.onControl
	f.mu.Unlock()
	go f.dispatch()
	// P31-11: this link is up, so the deny list converges now — the same
	// full-state sync the downstream path sends at registration. Dials AFTER
	// dispatch is started so the peer's answer cannot block the sync write,
	// and before connect() returns so a caller that revokes immediately
	// afterwards finds a link whose sync already carried the older entries.
	if onCtrl != nil {
		if ids, ok := f.denyListSnapshot(); ok && len(ids) > 0 {
			f.sendDenyListUpstream(ids)
		}
	}
	return nil
}

// dispatch reads upstream frames and delivers each agent payload to its local
// handler. When the socket dies the mirror is marked stale — the record stays
// visible, but no write may answer from it.
func (f *UplinkForwarder) dispatch() {
	for {
		f.mu.Lock()
		c := f.conn
		f.mu.Unlock()
		if c == nil {
			return
		}
		_, data, err := c.ReadMessage()
		if err != nil {
			f.mu.Lock()
			f.conn = nil
			f.closed = true
			// P30-20: the failure that took the link down is what a degraded
			// edge has to state. The last known peer and connect time stay
			// untouched — they are the last facts, not this error's.
			f.upstreamErr = fmt.Sprintf("forward link lost its upstream: %v", err)
			f.mu.Unlock()
			c.Close()
			if f.onLoss != nil {
				f.onLoss()
			}
			return
		}
		_, chanID, payload, perr := parseRelayFrame(data)
		if perr != nil {
			continue
		}
		if chanID == 0 {
			// A refusal aimed at ONE channel must reach that channel's client
			// instead of disappearing as a disconnect: the client is still
			// connected to the downstream server and can be told why. P22-06:
			// the channel's local twin (registry row, mirror, link record) is
			// torn down FIRST — a refusal means the upstream registration
			// never happened, so the registry must agree.
			var ctrl struct {
				Type      string `json:"type"`
				ChannelID uint32 `json:"channel_id"`
				Code      string `json:"code"`
				Reason    string `json:"reason"`
			}
			if json.Unmarshal(payload, &ctrl) == nil && ctrl.Type == "forward_refused" {
				f.mu.Lock()
				ch := f.links[ctrl.ChannelID]
				f.mu.Unlock()
				if ch != nil {
					if ch.onRefused != nil {
						ch.onRefused(ctrl.Code, ctrl.Reason)
					}
					out, _ := json.Marshal(map[string]string{
						"type": "error", "code": ctrl.Code, "error": ctrl.Reason,
					})
					ch.deliver(out)
				}
				continue
			}
			// P31-11: any OTHER channel-0 frame is handed to the registered
			// control handler — the peer's revocation and deny-list sync
			// arrive here. Unknown types are still ignored, so a newer peer's
			// frame cannot wedge this link.
			//
			// P31-44: the handler is told WHICH link this frame arrived on. That
			// is this forwarder's own id, and it is stated here because here is
			// where the socket is known — the receiver cannot recover it later
			// without guessing. It is the link the re-origination must exclude.
			f.mu.Lock()
			onCtrl := f.onControl
			f.mu.Unlock()
			if onCtrl != nil {
				onCtrl(f.linkID, payload)
			}
			continue
		}
		f.mu.Lock()
		ch := f.links[chanID]
		f.mu.Unlock()
		if ch != nil {
			ch.deliver(payload)
		}
	}
}

// uplinkChannel is one forwarded agent's slot on the uplink: where upstream
// frames are delivered locally, and (P22-06) what happens when the upstream
// refuses this channel after it opened — the refusal means the upstream
// registration never happened, so the channel's local twin must be torn
// down before anyone is told the registration failed.
type uplinkChannel struct {
	deliver   func([]byte)
	onRefused func(code, reason string)
}

// ForwardRegistration is what ForwardAgent needs: the agent's id, the chain to
// extend, where upstream frames should be delivered locally, and optionally
// what to do when the upstream refuses this channel after it opened.
type ForwardRegistration struct {
	AgentID   string
	Chain     Chain
	Deliver   func([]byte)
	OnRefused func(code, reason string)
}

// ForwardedLink is one agent's channel on the uplink.
type ForwardedLink struct {
	f     *UplinkForwarder
	chID  uint32
	Agent string
	Via   string
}

// Send writes one agent payload upstream.
func (l *ForwardedLink) Send(payload []byte) error {
	l.f.mu.Lock()
	c := l.f.conn
	l.f.mu.Unlock()
	if c == nil {
		return &ForwardRefusalError{
			Code:    RefusalMirrorStale,
			AgentID: l.Agent,
			Reason:  fmt.Sprintf("mirror is read-only: agent %s relayed via %s has no live upstream", l.Agent, l.Via),
		}
	}
	l.f.writeMu.Lock()
	defer l.f.writeMu.Unlock()
	return c.WriteMessage(websocket.BinaryMessage, makeRelayFrame(l.f.magic, l.chID, payload))
}

// Close drops the local channel registration. The agent is gone; the upstream
// learns it from channel_close.
func (l *ForwardedLink) Close() {
	l.f.mu.Lock()
	delete(l.f.links, l.chID)
	c := l.f.conn
	l.f.mu.Unlock()
	if c == nil {
		return
	}
	ctrl, _ := json.Marshal(map[string]interface{}{
		"type": "channel_close", "channel_id": l.chID, "relay_id": l.f.linkID,
	})
	l.f.writeMu.Lock()
	c.WriteMessage(websocket.BinaryMessage, makeRelayFrame(l.f.magic, 0, ctrl))
	l.f.writeMu.Unlock()
}

// ForwardAgent registers one agent upstream and returns the link that carries
// it. The chain is advanced by this hop before it is sent: a relay that
// forwards into a server already in its own uplink chain is the cycle the
// guard exists to refuse.
func (f *UplinkForwarder) ForwardAgent(req ForwardRegistration, first []byte) (*ForwardedLink, error) {
	next, err := req.Chain.Next(f.linkID)
	if err != nil {
		return nil, err
	}
	if err := f.connect(next); err != nil {
		return nil, err
	}

	f.mu.Lock()
	chID := f.nextCh
	f.nextCh++
	if req.Deliver != nil {
		f.links[chID] = &uplinkChannel{deliver: req.Deliver, onRefused: req.OnRefused}
	}
	c := f.conn
	closed := f.closed
	f.mu.Unlock()

	// P30-15 (FIX 6): the same guard Send already carries for this field. A
	// retired forwarder has conn=nil and closed=true, and connect() returns
	// early on both — so control reaches the write below with a nil socket.
	// RetireForwarder widened the only path to a cleared pointer from "target
	// change" (P21-04's stated out-of-scope case) to "any peer rename
	// concurrent with an inbound arrival", which makes the bare use a
	// reproducible nil-pointer panic on an operator action. Refuse by name
	// instead, and release the channel slot this call just reserved: a
	// refused registration never happened, so it must not leave a wired slot
	// behind for a later dispatch.
	if c == nil {
		f.mu.Lock()
		delete(f.links, chID)
		f.mu.Unlock()
		reason := fmt.Sprintf("link %s is retired: the forwarder was dropped before this registration", f.linkID)
		if closed {
			reason = fmt.Sprintf("link %s is closed: no live upstream carries this registration", f.linkID)
		}
		return nil, &ForwardRefusalError{
			Code:    RefusalMirrorStale,
			AgentID: req.AgentID,
			Reason:  fmt.Sprintf("mirror is read-only: agent %s relayed via %s has no live upstream (%s)", req.AgentID, f.linkID, reason),
		}
	}

	open, _ := json.Marshal(map[string]interface{}{
		"type": "channel_open", "channel_id": chID, "relay_id": f.linkID,
	})
	f.writeMu.Lock()
	if err := c.WriteMessage(websocket.BinaryMessage, makeRelayFrame(f.magic, 0, open)); err != nil {
		f.writeMu.Unlock()
		f.mu.Lock()
		delete(f.links, chID)
		f.mu.Unlock()
		return nil, fmt.Errorf("forward: channel_open: %w", err)
	}
	// The agent's first message (its AgentInfo) is the upstream's registration
	// signal on this channel — same order the relay sends it.
	if err := c.WriteMessage(websocket.BinaryMessage, makeRelayFrame(f.magic, chID, first)); err != nil {
		f.writeMu.Unlock()
		f.mu.Lock()
		delete(f.links, chID)
		f.mu.Unlock()
		return nil, fmt.Errorf("forward: first frame: %w", err)
	}
	f.writeMu.Unlock()

	return &ForwardedLink{f: f, chID: chID, Agent: req.AgentID, Via: f.linkID}, nil
}

// makeRelayFrame builds the 5-byte header + payload frame the relay wire
// format uses.
func makeRelayFrame(magic byte, chanID uint32, payload []byte) []byte {
	frame := make([]byte, 5+len(payload))
	frame[0] = magic
	binary.BigEndian.PutUint32(frame[1:5], chanID)
	copy(frame[5:], payload)
	return frame
}
