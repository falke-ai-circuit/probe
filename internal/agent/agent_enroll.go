package agent

// P31-13 — the agent half of enrolment: present the K2 that will be pinned.
//
// P31-10A minted the agent's K2 and reloaded it forever; the server could not
// learn it, so the pin table stayed empty until an operator typed a fingerprint
// in (SetAgentSecPin, the D14 act). This file is the missing call: the agent
// sends the PUBLIC half of the key it already holds to POST /api/v1/enroll, and
// the server records it as the binding the first sealed dial is checked against.
//
// WHY THE PRIVATE KEY NEVER MOVES. The seed is minted on the agent, by
// LoadOrCreateAgentIdentity, under the read-back rule P31-10A established: an
// agent that cannot prove its key reached disk refuses rather than holding it in
// memory. A server that minted the seed instead could produce sig_a for any
// agent, and §4.1 step 3's verification would then prove only that the server
// armed its own challenger — the client half would collapse into the server's
// word. Uploading the public key keeps exactly one party able to sign for the
// key the pin names.
//
// WHAT THIS FILE DOES NOT DO: it does not dial, does not store a certificate and
// does not decide a posture. It answers one question — "does the server hold MY
// key, before I dial?" — and the three outcomes are stated rather than inferred:
//
//	recorded      the server echoed this agent's fingerprint: the binding is in
//	              place and the pin gate can fire on first contact
//	not recorded  the server answered without the K2 half (v1.20.5 shape). Tolerated
//	              and REPORTED, never treated as success: an older server simply
//	              does not hold the binding, and the agent must be able to say so
//	              rather than believe it is pinned
//	refused       a typed code from the server (ENROLL_K2_MISMATCH and friends),
//	              surfaced as-is so the operator sees which key is which

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// enrollK2Timeout bounds the enrolment call. Short on purpose: enrolment is a
// one-shot operator-driven act, and a hanging enrol must not look like a hung
// agent.
const enrollK2Timeout = 20 * time.Second

// EnrollRefusal is the server's typed answer to a refused enrolment. The code is
// the stable wire string (protocol.CodeEnrollK2Mismatch and its family) and is
// never re-worded here: the operator's runbook is keyed on the code.
type EnrollRefusal struct {
	Code    string
	Message string
}

func (e *EnrollRefusal) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("enrollment refused: %s: %s", e.Code, e.Message)
}

// IsEnrollRefusal reports whether err is a typed enrolment refusal and returns
// the code, mirroring IsSealedRefusal so a caller classifies both the same way.
func IsEnrollRefusal(err error) (string, bool) {
	var er *EnrollRefusal
	if errors.As(err, &er) {
		return er.Code, true
	}
	return "", false
}

// EnrollResult is what the server actually said. K2Registered=false is the
// honest answer for a server that predates this unit — it is not an error, and
// it is not success either.
type EnrollResult struct {
	AgentID      string
	AgentName    string
	Certificate  string
	PrivateKey   string
	ServerCA     string
	K2Registered bool
	K2FP         string
}

// EnrollRequest is the POST body. agent_k2_pub is OPTIONAL on the wire in both
// directions: this build always sends it when it holds a key, and a server that
// predates P31-13 ignores it (encoding/json drops the unknown field).
type enrollK2Request struct {
	Token      string   `json:"token"`
	Capabilities []string `json:"capabilities,omitempty"`
	AgentK2Pub string   `json:"agent_k2_pub,omitempty"`
}

// enrollK2Response decodes both shapes: this build's (agent_k2_registered,
// agent_k2_fp, agent_name) and the v1.20.5 five-field body. The extra fields
// being absent is the normal case against an old server, not a decode error.
type enrollK2Response struct {
	AgentID           string   `json:"agent_id"`
	AgentName         string   `json:"agent_name"`
	Certificate       string   `json:"certificate"`
	PrivateKey        string   `json:"private_key"`
	ServerCA          string   `json:"server_ca"`
	Capabilities      []string `json:"capabilities"`
	AgentK2Registered bool     `json:"agent_k2_registered"`
	AgentK2FP         string   `json:"agent_k2_fp"`
}

// EnrollK2 presents this agent's K2 public key to the server at baseURL and
// reports whether the binding was recorded.
//
// Ordering is load-bearing and mirrors the handler's: the key is MINTED (and
// therefore persisted, with the read-back P31-10A added) BEFORE anything goes on
// the wire. An agent that cannot persist its K2 has nothing to enrol — it has a
// nonce — and this returns the store error rather than pretending a key that
// does not survive a restart is an identity.
//
// The response is checked against this agent's own key: a server that echoes a
// DIFFERENT fingerprint has recorded a binding for something else, and the agent
// refuses instead of dialling into a guaranteed PEER_ADMITTED_DENIED. That check
// is the only place the two halves are compared, which is why it lives here.
func (a *Agent) EnrollK2(baseURL, token string) (EnrollResult, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return EnrollResult{}, fmt.Errorf("enroll: no enrollment token")
	}
	ident, err := a.K2Identity()
	if err != nil {
		// The same posture P31-10A gives a handshake that cannot offer: this
		// host cannot persist an identity, so it must not present one. The
		// sentinel is internal/session's ErrIdentityStore, but this file does
		// NOT import that package — the P31-10 dark test asserts the exact
		// production importer set and agent_sec.go is the agent's only entry —
		// so the wrapped reason is carried, not the sentinel type.
		return EnrollResult{}, fmt.Errorf("enroll: K2 is unusable, refusing to enrol a key this agent cannot keep (AGENT_SEC_KEY_UNAVAILABLE): %v", err)
	}

	body, merr := json.Marshal(enrollK2Request{
		Token:      token,
		AgentK2Pub: base64.StdEncoding.EncodeToString(ident.Pub),
	})
	if merr != nil {
		return EnrollResult{}, fmt.Errorf("enroll: marshal request: %w", merr)
	}

	endpoint, perr := enrollmentEndpoint(baseURL)
	if perr != nil {
		return EnrollResult{}, perr
	}
	client := &http.Client{Timeout: enrollK2Timeout}
	resp, herr := client.Post(endpoint, "application/json", bytes.NewReader(body))
	if herr != nil {
		return EnrollResult{}, fmt.Errorf("enroll: post %s: %w", endpoint, herr)
	}
	defer resp.Body.Close()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if rerr != nil {
		return EnrollResult{}, fmt.Errorf("enroll: read response: %w", rerr)
	}

	var envelope struct {
		OK    bool             `json:"ok"`
		Data  enrollK2Response `json:"data"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if uerr := json.Unmarshal(raw, &envelope); uerr != nil {
		return EnrollResult{}, fmt.Errorf("enroll: %s answered HTTP %d with a body that is not a v1 response: %w",
			endpoint, resp.StatusCode, uerr)
	}
	if !envelope.OK {
		if envelope.Error != nil && envelope.Error.Code != "" {
			return EnrollResult{}, &EnrollRefusal{Code: envelope.Error.Code, Message: envelope.Error.Message}
		}
		return EnrollResult{}, fmt.Errorf("enroll: %s answered HTTP %d with no code", endpoint, resp.StatusCode)
	}

	out := EnrollResult{
		AgentID:      envelope.Data.AgentID,
		AgentName:    envelope.Data.AgentName,
		Certificate:  envelope.Data.Certificate,
		PrivateKey:   envelope.Data.PrivateKey,
		ServerCA:     envelope.Data.ServerCA,
		K2Registered: envelope.Data.AgentK2Registered,
		K2FP:         envelope.Data.AgentK2FP,
	}
	// A server that names the agent it recorded lets this side catch the one
	// silent failure a binding can have: the token names agent A, this process
	// declares agent B, and the pin would then be looked up under a name this
	// agent never presents. Refuse now, with the two names, rather than dial into
	// an ErrNoPin the operator cannot explain from the agent's logs.
	if out.AgentName != "" && a.cfg.Name != "" && out.AgentName != a.cfg.Name {
		return out, &EnrollRefusal{
			Code: "ENROLL_NAME_MISMATCH",
			Message: fmt.Sprintf("token enrolled agent %q but this process declares %q; the K2 binding is keyed by the declared name, so the pin would never match",
				out.AgentName, a.cfg.Name),
		}
	}
	if out.K2Registered {
		want := base64.StdEncoding.EncodeToString(ident.Pub)
		if out.K2FP != "" && out.K2FP != k2FingerprintOf(ident.Pub) {
			return out, &EnrollRefusal{
				Code: "ENROLL_K2_MISMATCH",
				Message: fmt.Sprintf("server recorded fp %s but this agent holds fp %s (pub %s); refusing to dial against a binding that is not this key",
					out.K2FP, k2FingerprintOf(ident.Pub), want[:8]+"..."),
			}
		}
	}
	return out, nil
}

// enrollmentEndpoint turns the agent's dial URL into the enrolment URL. The dial
// URL is a websocket URL with /ws on it; enrolment is the same host and port on
// the HTTP(S) surface. The transform is stated here, once, because an agent that
// guesses a different port enrols against nothing and blames the server.
func enrollmentEndpoint(baseURL string) (string, error) {
	v := strings.TrimSpace(baseURL)
	if v == "" {
		return "", fmt.Errorf("enroll: no server URL configured")
	}
	switch {
	case strings.HasPrefix(v, "wss://"):
		v = "https://" + strings.TrimPrefix(v, "wss://")
	case strings.HasPrefix(v, "ws://"):
		v = "http://" + strings.TrimPrefix(v, "ws://")
	case strings.HasPrefix(v, "http://"), strings.HasPrefix(v, "https://"):
	default:
		return "", fmt.Errorf("enroll: server URL %q has no ws/wss/http/https scheme", baseURL)
	}
	v = strings.TrimSuffix(v, "/")
	v = strings.TrimSuffix(v, "/ws")
	return v + "/api/v1/enroll", nil
}

// k2FingerprintOf is Identity.Fingerprint for a bare public key: SHA-256 hex,
// the same value the server stores and the operator compares. Computed here with
// stdlib rather than by importing internal/session, because the P31-10 dark test
// names agent_sec.go as this package's ONLY importer of that library and an
// import added for one hash call would be an allowlist change with no reason
// behind it.
func k2FingerprintOf(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}
