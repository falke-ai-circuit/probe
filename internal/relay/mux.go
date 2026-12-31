package relay

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/gorilla/websocket"
)

// FrameVersion is the protocol version byte for relay framing.
// Using a variable (not const) so it can be randomized per relay instance
// to prevent Suricata signature matching on a fixed byte at offset 0.
var frameMagic byte = 0x7B // default, overridden by Relay.Run()

// ControlMessage is sent on channelID=0 for relay lifecycle events.
type ControlMessage struct {
	Type      string `json:"type"` // "relay_register", "channel_open", "channel_close", "heartbeat", "peer_hello"
	ChannelID uint32 `json:"channel_id,omitempty"`
	RelayID   string `json:"relay_id,omitempty"`
	// P31-21 (F5): NOT used on relay_register any more. The uplink credential
	// is presented in the Bearer header of the same socket and that header is
	// what authenticates; carrying a second plaintext copy in the body put a
	// live credential into a frame anyone reading ws:// (or any log capturing
	// it) could keep. The field survives for credential_rotate, which is a
	// server→relay push and has no header to ride on, and it remains decodable
	// so a registration from an older relay still parses (the server ignores
	// the value; see handleRelayConnection).
	Token     string          `json:"token,omitempty"`
	AgentInfo json.RawMessage `json:"agent_info,omitempty"` // for channel_open: the agent's AgentInfo envelope
	Metadata  *RelayMetadata  `json:"metadata,omitempty"`   // Phase 4: relay topology metadata
	// P21-03: peer_hello carries the upstream server's identity down the
	// uplink; absent on every relay→server control message.
	Peer *PeerHello `json:"peer,omitempty"`
	// P21-07: credential_rotate carries a new credential down this relay's
	// own socket. TokenFP is the fingerprint of Token, so the relay can log
	// and report which credential it now holds without ever printing it.
	TokenFP string `json:"token_fp,omitempty"`
	// P22-05 (F5): the refusal code and reason the upstream names in a
	// forward_refused answer. Carried in ControlMessage so the relay and the
	// server share one struct, one spelling, one hop.
	RefusalCode   string `json:"code,omitempty"`
	RefusalReason string `json:"reason,omitempty"`
	// P31-122 (A3): the refusal ENVELOPE the agent is meant to read, already
	// sealed by the upstream server under the posture in force, base64'd into
	// this frame because the frame itself is relay framing and is never
	// E2E-sealed.
	//
	// The relay MUST NOT author these bytes and cannot: the payload key is the
	// fleet token hash, and a relay after credential rotation holds only its own
	// per-node secret. When this field is present the relay writes it to the
	// downstream agent verbatim; when it is absent (posture inactive, or an
	// older server) the relay falls back to its own plaintext envelope exactly
	// as before, so the pre-P31-122 wire is byte-identical.
	PayloadB64 string `json:"payload_b64,omitempty"`
	// P31-22: the route this sender BELIEVES this channel carries
	// (P31-03 §6.2). Additive on the existing channel_open frame — the
	// 5-byte framing header is untouched, so a peer too old to know the key
	// ignores it and a peer that never sends one is byte-identical to today.
	//
	// It is a CLAIM. Anyone able to open a channel can name any agent in it,
	// so nothing in this struct may gate admission, a deny decision, routing
	// or the registry — see the receiver's route_claim.go, which records it
	// and consents to nothing.
	Route *RouteClaim `json:"route,omitempty"`

	// P36-11: an `advertised_children` control frame sent AFTER registration,
	// when this relay's own client set changes. The receiver's read loop
	// (internal/server/relay_ws.go:1755) REPLACES its stored advertisement
	// with the list carried here, so this is a full snapshot from the same
	// advertisedSnapshot() source the registration frame uses — never a
	// delta. Without it a peer whose client connects after registration kept
	// reporting zero clients upstream.
	//
	// All four are omitempty so every other control frame (channel_open,
	// channel_close, peer_hello, refusal, …) is byte-identical to before.
	// Children keeps omitempty for the same reason: an empty claim decodes
	// on the receiver as an empty list (len 0), which is the honest
	// "advertises nothing" reading the server already renders.
	ServerID   string            `json:"server_id,omitempty"`
	HostID     string            `json:"host_id,omitempty"`
	Children   []AdvertisedChild `json:"children,omitempty"`
	Advertises bool              `json:"advertises,omitempty"`
}

// RouteClaim is the routing header P31-03 §6.2 puts on channel_open. Field
// names are the design's, not this implementation's invention:
//
//	agent_id   the route id the sender believes the channel carries
//	minter_id  the server the sender believes minted (named) that id
//	v          header version, so a later shape change is decidable
//
// What it is NOT: a cryptographic identity. §6.1 makes agent_id
// SHA-256(minter_id ‖ pubkey) in the design, and no producer in this unit can
// compute that — internal/relay holds no K2 material. What a relay CAN honestly
// declare is the id it composes for a channel it names itself
// (relay/<relay_id>/<name>, internal/relay/relay.go:70). That is what it
// writes, and the receiver treats it as a hint of exactly that strength.
type RouteClaim struct {
	AgentID  string `json:"agent_id,omitempty"`
	MinterID string `json:"minter_id,omitempty"`
	V        int    `json:"v,omitempty"`
}

// RelayMetadata carries relay topology information to the server.
// AdvertisedChild is one agent a relay reports as directly connected to
// itself. Defined here (not in internal/server) because RelayMetadata is a wire
// type and internal/relay may not import internal/server — the only other
// option is a duplicate struct in two packages, which is how two shapes drift
// apart on the wire.
//
// Forwarded says whether that agent's traffic reaches this server (true, so it
// is commandable from here) or is local-only to the relay (false: visible to
// the operator, not commandable from here).
type AdvertisedChild struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Version   string `json:"version,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Forwarded bool   `json:"forwarded"`
}

// RelayMetadata is what a relay declares at registration. Defined here rather
// than in relay.go so the wire shape can be read by both the relay and the
// server without either owning it.
type RelayMetadata struct {
	ListenAddr string `json:"listen_addr,omitempty"`
	MaxAgents  int    `json:"max_agents,omitempty"`
	Upstream   string `json:"upstream,omitempty"`
	AgentCount int    `json:"agent_count,omitempty"` // updated on channel_open/close
	// P17-02: the relay's own build version, stamped at registration. Empty on
	// pre-extension relays (honest absence, never defaulted).
	Version string `json:"version,omitempty"`
	// P30-01: what this registration claims about the machine it runs on.
	// The relay reports the host it runs on, so a forwarder link from the
	// SAME box can be proven to be that box rather than a second host.
	// Absent on older relays — absence is "no claim", never a merge.
	HostID string `json:"host_id,omitempty"`
	// Advertised is this relay's own directly connected agents, so the
	// upstream can render them under this relay's node instead of showing
	// an empty box. nil = no claim (pre-P30-01 relay); empty slice = a
	// claim of zero, which is a different and valid answer.
	//
	// NO omitempty: it erased the empty slice from the wire, so a relay that
	// advertises nothing was byte-identical to a relay too old to advertise —
	// the one distinction the receiver's `advertises` field exists to publish.
	// The tag, not just the type, is what carries the difference: a fresh relay
	// always emits the key ([] when it has no clients), and a pre-P30-01 relay
	// emits nothing because its binary has no field to emit.
	Advertised []AdvertisedChild `json:"advertised_children"`
	// P30-13: the server this relay IS, by the id the upstream already lists
	// it under (cfg.RelayID, the registration's own relay_id). Declared here
	// because the decode side has carried `server_id` since P30-01 and nothing
	// on this side ever produced one: the explicit-merge branch was reachable
	// only from a forwarder link or a hand-built struct, never from a real
	// relay session. Absent on relays too old to send it — absence is "no
	// claim", which the receiver answers with its guarded host-id path.
	ServerID string `json:"server_id,omitempty"`
	// P41-13: the operator-facing canonical name of this server (its TLS-host
	// DNS name, e.g. radxa-e54c). Display only: ServerID/relay_id stay the
	// identity that routes, policies and relay_delete are keyed on.
	ServerName string `json:"server_name,omitempty"`
	// P39-01: this relay IS a probe server — it serves its own downstream port.
	// Set from cfg.ListenAddr != "" at registration. Absent on older relays:
	// absence is "no claim" and the upstream keeps today's `relay` node type.
	ServerRole bool `json:"server_role,omitempty"`
}

// Frame parses a relay framing header from a byte slice.
// Returns: magic byte, channelID, payload, error.
func ParseFrame(data []byte) (byte, uint32, []byte, error) {
	if len(data) < 5 {
		return 0, 0, nil, fmt.Errorf("frame too short: %d bytes", len(data))
	}
	magic := data[0]
	chanID := binary.BigEndian.Uint32(data[1:5])
	payload := data[5:]
	return magic, chanID, payload, nil
}

// MakeFrame constructs a framed message for sending over the upstream WebSocket.
func MakeFrame(magic byte, chanID uint32, payload []byte) []byte {
	frame := make([]byte, 5+len(payload))
	frame[0] = magic
	binary.BigEndian.PutUint32(frame[1:5], chanID)
	copy(frame[5:], payload)
	return frame
}

// MakeControlFrame constructs a control message frame (channelID=0).
func MakeControlFrame(magic byte, msg ControlMessage) ([]byte, error) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("marshal control message: %w", err)
	}
	return MakeFrame(magic, 0, payload), nil
}

// ChannelMap manages the mapping of channelID → downstream agent connection.
// It is safe for concurrent use.
type ChannelMap struct {
	mu       sync.RWMutex
	channels map[uint32]*Channel
	nextID   atomic.Uint32
}

// Channel represents a single downstream agent connection through the relay.
type Channel struct {
	ID      uint32
	Conn    *websocket.Conn // downstream agent WebSocket connection (nil for virtual channels)
	OnClose func()
	sendBuf chan []byte // buffered messages waiting for upstream
	closed  bool
	closeMu sync.Mutex
	// NestedWrite is set for virtual channels (relay chaining) to forward
	// server→agent traffic back through the nested relay's connection.
	// It takes (ourChanID, payload) and returns an error.
	NestedWrite func(ourChanID uint32, payload []byte) error
	// P21-07: FirstFrame is the downstream client's first message (its
	// AgentInfo envelope). It is kept so a re-registration after an uplink
	// reconnect can replay it and the agent re-forms on the server without
	// the agent itself reconnecting.
	FirstFrame []byte
}

const (
	defaultBufferSize   = 256
	defaultChannelStart = 1
)

// NewChannelMap creates a new ChannelMap.
func NewChannelMap() *ChannelMap {
	cm := &ChannelMap{
		channels: make(map[uint32]*Channel),
	}
	cm.nextID.Store(defaultChannelStart)
	return cm
}

// Alloc allocates a new channel ID and registers the channel.
func (cm *ChannelMap) Alloc(conn *websocket.Conn, onClose func()) *Channel {
	id := cm.nextID.Add(1)
	if id == 0 { // wrapped around — skip 0 (reserved for control)
		id = cm.nextID.Add(1)
	}
	ch := &Channel{
		ID:      id,
		Conn:    conn,
		OnClose: onClose,
		sendBuf: make(chan []byte, defaultBufferSize),
	}
	cm.mu.Lock()
	cm.channels[id] = ch
	cm.mu.Unlock()
	return ch
}

// AllocVirtual allocates a channel ID without a downstream WebSocket connection.
// Used for relay chaining where the downstream is a nested relay and traffic
// flows through the nested relay's connection rather than a direct WebSocket.
func (cm *ChannelMap) AllocVirtual(onClose func()) *Channel {
	id := cm.nextID.Add(1)
	if id == 0 {
		id = cm.nextID.Add(1)
	}
	ch := &Channel{
		ID:      id,
		Conn:    nil, // no direct connection — virtual channel
		OnClose: onClose,
		sendBuf: make(chan []byte, defaultBufferSize),
	}
	cm.mu.Lock()
	cm.channels[id] = ch
	cm.mu.Unlock()
	return ch
}

// Get returns the channel for the given ID, or nil if not found.
func (cm *ChannelMap) Get(id uint32) *Channel {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.channels[id]
}

// Close marks a channel as closed and removes it from the map.
func (cm *ChannelMap) Close(id uint32) {
	cm.mu.Lock()
	ch, ok := cm.channels[id]
	if ok {
		delete(cm.channels, id)
	}
	cm.mu.Unlock()
	if ch != nil {
		ch.close()
	}
}

// All returns a snapshot of all active channels.
func (cm *ChannelMap) All() []*Channel {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	result := make([]*Channel, 0, len(cm.channels))
	for _, ch := range cm.channels {
		result = append(result, ch)
	}
	return result
}

// Count returns the number of active channels.
func (cm *ChannelMap) Count() int {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return len(cm.channels)
}

func (ch *Channel) close() {
	ch.closeMu.Lock()
	defer ch.closeMu.Unlock()
	if ch.closed {
		return
	}
	ch.closed = true
	close(ch.sendBuf)
	if ch.OnClose != nil {
		ch.OnClose()
	}
}

// IsClosed returns true if the channel has been closed.
func (ch *Channel) IsClosed() bool {
	ch.closeMu.Lock()
	defer ch.closeMu.Unlock()
	return ch.closed
}

// QueueMessage attempts to buffer a message for upstream delivery.
// Returns false if the buffer is full (backpressure — caller should close channel).
func (ch *Channel) QueueMessage(data []byte) bool {
	select {
	case ch.sendBuf <- data:
		return true
	default:
		return false // buffer full
	}
}

// Drain returns the channel's buffered message queue for consumption.
func (ch *Channel) Drain() <-chan []byte {
	return ch.sendBuf
}
