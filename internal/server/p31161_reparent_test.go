package server

// P31-161 — a direct client that landed locally because no uplink existed at
// its arrival is re-parented when the uplink comes up, without a client
// reconnect. Measured window: DecideForward rule 1 landed balrog-win local one
// second before the uplink came up, and nothing re-evaluated the decision.
//
// The upstream here is a bare websocket peer that answers relay_register with
// peer_hello and COUNTS what the forwarder sends: channel_open frames and
// per-agent agent_info registrations. Counts are what make "forwarded once, not
// duplicated" an assertion instead of a timing guess.

import (
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type p31161Upstream struct {
	ts *httptest.Server

	mu      sync.Mutex
	conns   int
	opens   int
	dataFrm int
	regs    map[string]int // agent name -> agent_info registration frames
}

func newP31161Upstream(t *testing.T) *p31161Upstream {
	t.Helper()
	u := &p31161Upstream{regs: make(map[string]int)}
	up := &websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	u.ts = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		magic := byte(0x50)
		c, err := up.Upgrade(rw, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		u.mu.Lock()
		u.conns++
		u.mu.Unlock()
		for {
			_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
			_, data, rerr := c.ReadMessage()
			if rerr != nil {
				return
			}
			m, chanID, payload, perr := parseRelayFrame(data)
			if perr != nil {
				continue
			}
			magic = m
			if chanID == 0 {
				var ctrl struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(payload, &ctrl) != nil {
					continue
				}
				switch ctrl.Type {
				case "relay_register":
					hello, _ := json.Marshal(map[string]interface{}{
						"type": "peer_hello",
						"peer": map[string]interface{}{"id": "p31161-up", "name": "p31161-upstream", "version": "v-test", "listen_addr": ""},
					})
					frame := make([]byte, 5+len(hello))
					frame[0] = m
					binary.BigEndian.PutUint32(frame[1:5], 0)
					copy(frame[5:], hello)
					if err := c.WriteMessage(websocket.BinaryMessage, frame); err != nil {
						return
					}
				case "channel_open":
					u.mu.Lock()
					u.opens++
					u.mu.Unlock()
				}
				_ = magic
				continue
			}
			u.mu.Lock()
			u.dataFrm++
			u.mu.Unlock()
			var env struct {
				Type   string          `json:"type"`
				Result json.RawMessage `json:"result"`
			}
			if json.Unmarshal(payload, &env) != nil || env.Type != "agent_info" {
				continue
			}
			var info struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(env.Result, &info) != nil || info.Name == "" {
				continue
			}
			u.mu.Lock()
			u.regs[info.Name]++
			u.mu.Unlock()
		}
	}))
	t.Cleanup(u.ts.Close)
	return u
}

func (u *p31161Upstream) url() string {
	return "ws" + strings.TrimPrefix(u.ts.URL, "http") + "/ws"
}

func (u *p31161Upstream) counts() (conns, opens, dataFrames int, regs map[string]int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	cp := make(map[string]int, len(u.regs))
	for k, v := range u.regs {
		cp[k] = v
	}
	return u.conns, u.opens, u.dataFrm, cp
}

func (u *p31161Upstream) registrations(name string) int {
	_, _, _, regs := u.counts()
	return regs[name]
}

// TestP31161_UplinkUpReparentsLocalLanding is cell C2/C4: a client lands local
// with no uplink (the measured window), the uplink is then wired, and the
// decision flips and forwards the client upstream exactly once — no second
// registration on the re-parent path.
func TestP31161_UplinkUpReparentsLocalLanding(t *testing.T) {
	up := newP31161Upstream(t)
	down, downTS, cleanup := p2104Server(t)
	defer func() { down.Close(); cleanup() }()

	// The periodic timer is a separate cell; pin it out of this one so the ONLY
	// thing that can move the client here is the uplink-up hook.
	down.SetPendingReconcilePeriod(time.Hour)
	down.SetForwarderID("relay-ds")
	// The measured client was policy-forwarded (relay_all on radxa); the
	// default per-agent policy is `local`, so name the policy explicitly.
	if err := down.SetForwardPolicy("balrog-win", PolicyRelay); err != nil {
		t.Fatalf("set forward policy: %v", err)
	}

	conn := p2104DialAgent(t, downTS, "balrog-win")
	defer conn.Close()

	p2104Wait(t, "local registration", func() bool { return p2104RegistryHas(down, "balrog-win") })
	p2104Wait(t, "pending local landing recorded", func() bool {
		ids := down.PendingLocalLandings()
		return len(ids) == 1 && ids[0] == "balrog-win"
	})

	// The decision BEFORE the uplink: rule 1 lands it locally.
	policy := down.forwardPolicyFor("balrog-win")
	before, berr := DecideForward("balrog-win", policy, down.serverChainID(), down.forwardLinkID(), down.uplinkForward() != nil, Chain{})
	if berr != nil {
		t.Fatalf("DecideForward before uplink: %v", berr)
	}
	if before.Forward {
		t.Fatalf("decision before the uplink: Forward=true (%s), want local", before.Reason)
	}
	if got := up.registrations("balrog-win"); got != 0 {
		t.Fatalf("upstream saw %d registration(s) before the uplink was wired, want 0", got)
	}
	if _, ok := down.mirroredAgent("balrog-win"); ok {
		t.Fatal("a mirror record exists before the uplink was wired")
	}

	// The uplink comes up.
	down.SetUplinkForwardTarget(up.url(), "test-token")

	// The decision FLIPS on the same arrival — no client reconnect happened.
	after, aerr := DecideForward("balrog-win", policy, down.serverChainID(), down.forwardLinkID(), down.uplinkForward() != nil, Chain{})
	if aerr != nil {
		t.Fatalf("DecideForward after uplink: %v", aerr)
	}
	if !after.Forward {
		t.Fatalf("decision after the uplink: Forward=false (%s), want forwarded", after.Reason)
	}

	p2104Wait(t, "upstream registration of balrog-win", func() bool {
		return up.registrations("balrog-win") == 1
	})
	p2104Wait(t, "mirror record after re-parent", func() bool {
		_, ok := down.mirroredAgent("balrog-win")
		return ok
	})

	// C4: forwarded ONCE, not duplicated. One channel, one registration, one
	// mirror, one link, and the pending record is retired.
	_, opens, _, regs := up.counts()
	if opens != 1 || regs["balrog-win"] != 1 {
		t.Fatalf("upstream after re-parent: channel_open=%d agent_info=%d, want 1/1", opens, regs["balrog-win"])
	}
	if m := down.MirroredAgents(); len(m) != 1 || m[0].AgentID != "balrog-win" || !m[0].Relayed {
		t.Fatalf("mirror after re-parent: %+v, want one relayed balrog-win", m)
	}
	down.forwardMu.RLock()
	links := len(down.forwardLinks)
	down.forwardMu.RUnlock()
	if links != 1 {
		t.Fatalf("forwardLinks after re-parent: %d, want 1", links)
	}
	if ids := down.PendingLocalLandings(); len(ids) != 0 {
		t.Fatalf("pending landings after re-parent: %v, want none", ids)
	}

	// Re-running the reconcile must be a no-op: the guard is the count.
	for i := 0; i < 3; i++ {
		if moved := down.reconcilePendingLandings(); moved != 0 {
			t.Fatalf("reconcile pass %d moved %d client(s), want 0", i, moved)
		}
	}
	time.Sleep(120 * time.Millisecond)
	_, opens, _, regs = up.counts()
	if opens != 1 || regs["balrog-win"] != 1 {
		t.Fatalf("after repeated reconcile: channel_open=%d agent_info=%d, want 1/1 (double-forward)", opens, regs["balrog-win"])
	}
}

// TestP31161_PeriodicReconcileReparentsLocalLanding is cell C1's timer half:
// the target appears by a path that does NOT call the setter, and the periodic
// reconcile is what moves the waiting client upstream.
func TestP31161_PeriodicReconcileReparentsLocalLanding(t *testing.T) {
	up := newP31161Upstream(t)
	down, downTS, cleanup := p2104Server(t)
	defer func() { down.Close(); cleanup() }()

	down.SetPendingReconcilePeriod(20 * time.Millisecond)
	down.SetForwarderID("relay-ds")
	if err := down.SetForwardPolicy("balrog-timer", PolicyRelay); err != nil {
		t.Fatalf("set forward policy: %v", err)
	}

	conn := p2104DialAgent(t, downTS, "balrog-timer")
	defer conn.Close()
	p2104Wait(t, "local registration", func() bool { return p2104RegistryHas(down, "balrog-timer") })
	p2104Wait(t, "pending local landing recorded", func() bool {
		return len(down.PendingLocalLandings()) == 1
	})

	// Wire the target WITHOUT SetUplinkForwardTarget/ReDeclareUpstream: no
	// uplink-up hook fires, so only a reconcile pass can re-parent the client.
	down.forwardMu.Lock()
	down.forwardURL = up.url()
	down.forwardToken = "test-token"
	down.forwardMu.Unlock()

	p2104Wait(t, "timer re-parent", func() bool {
		return up.registrations("balrog-timer") == 1
	})
	time.Sleep(120 * time.Millisecond) // let several periods elapse
	_, opens, _, regs := up.counts()
	if opens != 1 || regs["balrog-timer"] != 1 {
		t.Fatalf("after periodic reconcile: channel_open=%d agent_info=%d, want 1/1", opens, regs["balrog-timer"])
	}
	if ids := down.PendingLocalLandings(); len(ids) != 0 {
		t.Fatalf("pending landings after timer re-parent: %v, want none", ids)
	}
}

// TestP31161_PeerAdoptionReparentsLocalLanding drives the measured path itself:
// peer adoption calls ReDeclareUpstream, which is where the uplink is wired in
// production. The real downstream registers the client upstream on adoption.
func TestP31161_PeerAdoptionReparentsLocalLanding(t *testing.T) {
	up, upTS, upCleanup := p2104Server(t)
	defer upCleanup()
	down, downTS, downCleanup := p2104Server(t)
	defer func() { down.Close(); downCleanup() }()

	down.SetForwarderID("relay-ds")
	if err := down.SetForwardPolicy("balrog-adopt", PolicyRelay); err != nil {
		t.Fatalf("set forward policy: %v", err)
	}

	conn := p2104DialAgent(t, downTS, "balrog-adopt")
	defer conn.Close()
	p2104Wait(t, "local registration", func() bool { return p2104RegistryHas(down, "balrog-adopt") })
	p2104Wait(t, "pending local landing recorded", func() bool {
		return len(down.PendingLocalLandings()) == 1
	})

	want := "relay/relay-ds/balrog-adopt"
	if p2104RegistryHas(up, want) {
		t.Fatal("upstream already lists the agent before adoption")
	}

	down.ReDeclareUpstream(upTS.URL, "test-token", "relay-ds")

	p2104Wait(t, "upstream registration on adoption "+want, func() bool {
		return p2104RegistryHas(up, want)
	})
	p2104Wait(t, "mirror record after adoption", func() bool {
		_, ok := down.mirroredAgent("balrog-adopt")
		return ok
	})
	// C4: exactly one upstream row carries the agent.
	rows := 0
	for _, rec := range up.registry.ListAgents() {
		if strings.Contains(rec.AgentID, "balrog-adopt") {
			rows++
		}
	}
	if rows != 1 {
		t.Fatalf("upstream registry rows for balrog-adopt: %d, want 1", rows)
	}
}
