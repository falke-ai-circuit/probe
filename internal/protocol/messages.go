package protocol

import (
	"encoding/json"
	"fmt"
	"time"
)

// Message types
const (
	// Agent → Server
	TypePing  = "ping"
	TypePong  = "pong"

	// Commands (Server → Agent)
	TypeExec          = "exec"
	TypeExecPTY       = "exec_pty"
	TypeFSList        = "fs_list"
	TypeFSStat        = "fs_stat"
	TypeFSRead        = "fs_read"
	TypeFileSave      = "file_save"
	TypeFileRemove    = "file_remove"
	TypeFSMove        = "fs_move"
	TypeFSMkdir       = "fs_mkdir"
	TypeFSHash        = "fs_hash"
	TypeCapture       = "capture"
	TypeDisplayRegion = "display_region"
	TypeDisplayInfo   = "display_info"
	TypePointerClick  = "pointer_click"
	TypeTextInput     = "text_input"
	TypeKeyPress      = "keypress"
	TypeKeyCombo      = "keycombo"
	TypeHealth        = "health"
	TypeTaskList      = "task_list"
	TypeTaskStop      = "task_stop"
	TypeOpenLink      = "open_link"
	TypeNotify        = "notify"
	TypeClipboardRead  = "clipboard_read"
	TypeClipboardWrite = "clipboard_write"
	TypeTokenRotate    = "token_rotate"    // Server → Agent: rotate token (new name)
	TypeAuthRefresh    = "auth_refresh"    // DEPRECATED alias for TypeTokenRotate (backward compat)
	TypeTokenRefresh   = "token_refresh"   // Agent → Server: request proactive token rotation (new name)
	TypeAuthRequest    = "auth_request"    // DEPRECATED alias for TypeTokenRefresh (backward compat)
	TypeStreamBegin   = "stream_begin"
	TypeStreamEnd     = "stream_end"
	TypeStreamData    = "stream_data" // Agent → Server: individual video frame (base64 JPEG)

	// P13-01 (§5.5 rows 6, 8, 9, 13, 14): the five new selector-bearing wire
	// commands. The server routes exist and enforce the allow-list; the
	// platform backends are later units, so the agent answers PRIMITIVE_
	// UNSUPPORTED/NO_BACKEND rather than pretending the primitive ran.
	TypePointerMove   = "pointer_move"
	TypePointerScroll = "pointer_scroll"
	TypePointerDrag   = "pointer_drag"
	TypeUITree        = "ui_tree"
	TypeUIWindow      = "ui_window"

	// Sensor subsystem (v1.14.0) — generic on-demand data read.
	// Sensors are stateless, OS-independent (stdlib only), and return
	// a single JSON payload. See internal/agent/sensors_*.go.
	TypeSensorList    = "sensor_list"     // Server → Agent: list available sensors
	TypeSensorRead    = "sensor_read"     // Server → Agent: read a single sensor value
	TypeSensorResult  = "sensor_result"   // Agent → Server: sensor reading payload
	TypeSensorError   = "sensor_error"    // Agent → Server: sensor read failed

	// TCP tunnel — Server → Agent: open a tunnel to a target host:port
	TypeTunnelOpen    = "tunnel_open"
	TypeTunnelClose   = "tunnel_close"
	TypeTunnelData    = "tunnel_data"    // bidirectional data frame
	TypeTunnelOpened  = "tunnel_opened"  // Agent → Server: tunnel established
	TypeTunnelClosed  = "tunnel_closed"  // Agent → Server: tunnel closed
	TypeTunnelError   = "tunnel_error"   // Agent → Server: tunnel error

	// TunnelProbe is the create-time readiness gate (P21-06): the server
	// asks the agent to prove the target is reachable BEFORE any listen port
	// is published. The agent answers TypeTunnelProbeResult with ready=true,
	// or an error envelope carrying the dial failure verbatim.
	TypeTunnelProbe       = "tunnel_probe"
	TypeTunnelProbeResult = "tunnel_probe_result"

	// Traffic sniffer — server-side handlers exist in tunnel.go but agent
	// doesn't implement them yet. SniffStart/Stop ARE used by the server's
	// handleAgentSniff/handleAgentSniffStop. SniffData/Started/Stopped are
	// reserved for future agent→server capture frames (not yet implemented).
	TypeSniffStart    = "sniff_start"
	TypeSniffStop     = "sniff_stop"

	// MITM TCP proxy — agent listens on a local port, forwards to target, logs all traffic
	TypeMitmStart    = "mitm_start"
	TypeMitmStop     = "mitm_stop"
	TypeMitmData     = "mitm_data"     // captured traffic frame (direction + hex data)
	TypeMitmStarted  = "mitm_started"
	TypeMitmStopped  = "mitm_stopped"

	// Debugger — attach to process, read memory, dump modules
	TypeDebugAttach   = "debug_attach"
	TypeDebugDetach   = "debug_detach"
	TypeDebugReadMem  = "debug_read_mem"
	TypeDebugModules  = "debug_modules"
	TypeDebugMemQuery = "debug_mem_query"

	// Process control (Server → Agent)
	TypeProcList      = "proc_list"
	TypeProcKill      = "proc_kill"
	TypeProcStart     = "proc_start"
	TypeProcListResult   = "proc_list_result"
	TypeProcKillResult   = "proc_kill_result"
	TypeProcStartResult  = "proc_start_result"

	// Agent self-update (Server → Agent)
	TypeAgentUpdate     = "agent_update"      // Server tells agent to download + start new binary
	TypeAgentUpdateResult = "agent_update_result" // Agent confirms: new process started, old PID reported

	// Phase 4: Dynamic mode switching
	TypeModeControl       = "mode_control"        // Server → Agent: start/stop a mode (serve/connect/relay)
	TypeModeControlResult = "mode_control_result"  // Agent → Server: confirms mode change
	TypeModeStatus        = "mode_status"          // Agent → Server: reports current mode status
	TypeForwardPolicy     = "forward_policy"       // Server → Agent: set client forwarding policy (relay/local)
	TypeReconfigure       = "reconfigure"          // Server → Agent: reconnect to new server address

	// --- Phase 7: New capabilities ---

	// SOCKS5 Proxy (Server → Agent)
	TypeSocks5Start  = "socks5_start"
	TypeSocks5Stop   = "socks5_stop"
	TypeSocks5Result = "socks5_result"

	// Port Forwarding (Server → Agent)
	TypePortForward       = "port_forward"
	TypePortForwardResult = "port_forward_result"

	// Port Scanning (Server → Agent)
	TypePortScan       = "port_scan"
	TypePortScanResult = "port_scan_result"

	// Net Connections (Server → Agent)
	TypeNetConnections       = "net_connections"
	TypeNetConnectionsResult = "net_connections_result"

	// Autostart (Server → Agent)
	TypeAutostartEnable  = "autostart_enable"
	TypeAutostartDisable = "autostart_disable"
	TypeAutostartStatus  = "autostart_status"
	TypeAutostartResult  = "autostart_result"

	// File Search (Server → Agent)
	TypeFileSearch       = "file_search"
	TypeFileSearchResult = "file_search_result"

	// System Info (Server → Agent)
	TypeSysInfo       = "sysinfo"
	TypeSysInfoResult = "sysinfo_result"

	// P8-04: detached jobs. A detached exec returns a launch handle at once;
	// job_status and job_log are served from the on-disk spool, so they keep
	// working after the launching agent has died and been restarted.
	TypeJobStatus       = "job_status"
	TypeJobStatusResult = "job_status_result"
	TypeJobLog          = "job_log"
	TypeJobLogResult    = "job_log_result"

	// Results (Agent → Server)
	TypeExecResult          = "exec_result"
	TypeFSListResult       = "fs_list_result"
	TypeFSStatResult       = "fs_stat_result"
	TypeFSReadResult       = "fs_read_result"
	TypeFileSaveResult     = "file_save_result"
	TypeFileRemoveResult   = "file_remove_result"
	TypeFSMoveResult       = "fs_move_result"
	TypeFSMkdirResult      = "fs_mkdir_result"
	TypeFSHashResult       = "fs_hash_result"
	TypeCaptureResult      = "capture_result"
	TypeDisplayInfoResult  = "display_info_result"
	TypePointerClickResult = "pointer_click_result"
	TypePointerScrollResult = "pointer_scroll_result"
	TypeTextInputResult    = "text_input_result"
	TypeKeyPressResult     = "keypress_result"
	TypeKeyComboResult     = "keycombo_result"
	TypeHealthResult       = "health_result"
	TypeTaskListResult     = "task_list_result"
	TypeTaskStopResult     = "task_stop_result"
	TypeOpenLinkResult     = "open_link_result"
	TypeNotifyResult       = "notify_result"
	TypeClipboardReadResult  = "clipboard_read_result"
	TypeClipboardWriteResult = "clipboard_write_result"
	TypeTokenRotateResult   = "token_rotate_result" // new name
	TypeAuthRefreshResult   = "auth_refresh_result"  // DEPRECATED alias (backward compat)
	TypeStreamBeginResult   = "stream_begin_result"
	TypeStreamEndResult     = "stream_end_result"
	TypeError               = "error"
)

// Error codes
const (
	ErrTimeout           = "TIMEOUT"
	ErrPermissionDenied  = "PERMISSION_DENIED"
	ErrNotFound          = "NOT_FOUND"
	ErrInvalidParams     = "INVALID_PARAMS"
	ErrPlatformNotSupported = "PLATFORM_NOT_SUPPORTED"
	ErrInternal          = "INTERNAL_ERROR"
	// P8-05: fs-write refusals. A zero-byte or short write is never an "ok".
	ErrFSWriteEmptyData      = "FS_WRITE_EMPTY_DATA"
	ErrFSWriteEmpty          = "FS_WRITE_EMPTY"
	ErrFSWriteSizeMismatch   = "FS_WRITE_SIZE_MISMATCH"
	ErrFSWriteDigestMismatch = "FS_WRITE_DIGEST_MISMATCH"
	// P8-04: the launching binary has no guardian entry point, so a detached
	// job would have no executor and no cleanup. Refused at launch.
	ErrGuardianUnavailable = "GUARDIAN_UNAVAILABLE"
	// P8-03: exec{as:"SYSTEM"} on an agent whose principal is not SYSTEM.
	// A typed refusal naming the prerequisite — never a silent unelevated run.
	ErrElevationUnavailable = "ELEVATION_UNAVAILABLE"
	// P8-03: the agent does not implement the as:"SYSTEM" contract (old build).
	ErrUnsupportedAgent = "UNSUPPORTED_AGENT"
	// P13-01 (§5.5 E2): a context-scoped result that omits context_ref from an
	// agent that advertises the selector. A protocol breach, never a success.
	ErrProtocolViolation = "PROTOCOL_VIOLATION"
	// P13-01 (§11): the primitive has no implementation in this build. 501 —
	// distinct from a policy refusal (403) and from an observed failure (200).
	ErrPrimitiveUnsupported = "PRIMITIVE_UNSUPPORTED"
	// P13-02 (§11): the platform's own security model forbids the primitive for
	// this principal. 403 — a policy answer, not a missing backend.
	ErrPrimitiveRefused = "PRIMITIVE_REFUSED"
)

// DecodeEnvelope decodes one wire frame into an Envelope.
//
// P28-03: refusals written before this unit used a FLAT shape —
// {"type":"error","code":"...","error":"..."} — which a struct-exact decode
// rejects (`cannot unmarshal string into Go struct field Envelope.error of type
// protocol.ErrorInfo`). The frame was then lost entirely: the agent answered
// "invalid JSON" and redialed with no delay. The tolerant path below converts
// only that legacy refusal shape; every other decode failure is still an error,
// so malformed traffic does not get a second chance at being meaningful.
//
// New writers must emit the Envelope shape (Error *ErrorInfo). This exists for
// a not-yet-upgraded peer on either side of a rolling upgrade.
func DecodeEnvelope(raw []byte) (Envelope, error) {
	var env Envelope
	err := json.Unmarshal(raw, &env)
	if err == nil {
		return env, nil
	}
	var flat struct {
		ID    string `json:"id"`
		Type  string `json:"type"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if ferr := json.Unmarshal(raw, &flat); ferr == nil && flat.Type == "error" && flat.Code != "" {
		return Envelope{
			ID:    flat.ID,
			Type:  "error",
			Error: &ErrorInfo{Code: flat.Code, Message: flat.Error},
		}, nil
	}
	return Envelope{}, err
}

// Envelope is the top-level message wrapper.
type Envelope struct {
	ID     string          `json:"id"`
	Type   string          `json:"type"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ErrorInfo      `json:"error,omitempty"`
	Bypass bool            `json:"bypass,omitempty"` // when true, skip permission check (user-approved override)
}

// ErrorInfo represents an error response.
type ErrorInfo struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Detail carries structured refusal evidence (e.g. the observed principal
	// and the remediation for ELEVATION_UNAVAILABLE). Additive: old callers
	// that only read Code/Message are unaffected.
	Detail map[string]interface{} `json:"detail,omitempty"`
}

// --- Agent Info (sent on connect) ---
type AgentInfo struct {
	Name            string   `json:"name"`
	Version         string   `json:"version"`
	OS              string   `json:"os"`
	Arch            string   `json:"arch"`
	Mode            string   `json:"mode"` // "outbound", "inbound", "dual"`
	ProtocolVersion string   `json:"protocol_version,omitempty"` // "1" = original, "2" = post-refactor. Missing = "1" (old agent).
	Capabilities    []string `json:"capabilities,omitempty"` // capabilities the agent advertises (e.g. "exec", "filesystem", "capture")
	// P33-19: the agent declares that this host also runs a probe server
	// (`probe serve`). Display-only marker for /api/v1/topology, so the graph
	// paints the node with the server glyph instead of a client circle.
	// Absent = no claim (a plain client, or an agent too old to say).
	ServerRole bool `json:"server_role,omitempty"`
}

// --- Command params ---
type ExecParams struct {
	Command string            `json:"command"`
	Timeout int               `json:"timeout,omitempty"` // seconds, default 60
	WorkDir string            `json:"workdir,omitempty"`
	Env     map[string]string `json:"env,omitempty"`

	// P8-03: As selects the principal the command must run under.
	// "" or "current" = today's behaviour (the agent's own principal).
	// "SYSTEM" = a declaration that is VERIFIED against the principal, never
	// an escalation primitive: an agent that is not already SYSTEM refuses
	// with ELEVATION_UNAVAILABLE instead of attempting a runtime trick.
	// Unknown values are refused with INVALID_PARAMS.
	As string `json:"as,omitempty"`

	// P8-04: detached execution. Detach=true returns immediately with a job
	// handle and runs the command outside the per-call deadline, under a
	// guardian process that outlives this agent. OnDeath is a command the
	// guardian runs when the job fails, is killed, or the agent dies before
	// the job finished. JobTimeoutS bounds the detached job itself (0 =
	// the caller's Timeout, or defaultTimeout when that is also 0).
	Detach      bool   `json:"detach,omitempty"`

	// P8-07 (P8-02 §6.2): a credential is referenced by NAME, never by value.
	// The value travels in a separate TypeCredentialDeliver envelope delivered
	// immediately before this exec. CredentialMode is "stdin" (default) or
	// "env"; stdin is the default because it is absent from argv.
	Credential     string `json:"credential,omitempty"`
	CredentialMode string `json:"credential_mode,omitempty"`
	// P8-18 (P8-17 C6): JobID is the caller's job claim. When set, the
	// credential handle minted for this exec is bound to it: any other exec
	// presenting a different job_id is refused with CREDENTIAL_JOB_MISMATCH.
	// Additive and optional — a caller that omits it sees today's behaviour.
	JobID       string `json:"job_id,omitempty"`
	OnDeath     string `json:"on_death,omitempty"`
	JobTimeoutS int    `json:"job_timeout_s,omitempty"`

	// P13-01 (§5.1): the selector, canonical form. nil = absent = the agent's
	// own context (today's behaviour). Session is the wts alias; the server and
	// agent both validate range/conflict before any dispatch.
	Context *string `json:"context,omitempty"`
	Session *int    `json:"session,omitempty"`

	// P8-10 (P8-02 §8.4): idempotency_key makes the call replay-safe. The
	// same key on the same agent returns the stored envelope with
	// replayed=true and does NOT dispatch a second time. The field is
	// server-side only — it is never forwarded to the agent, so an old
	// agent is unaffected by it.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// Selector implements SelectorCarrier. Exec carries a selector like every other
// context-scoped command: without this method the server's type assertion fails,
// E1/E2 are skipped, and a selector sent to /exec is forwarded and silently
// ignored by a pre-1.21 agent (§5.5 row 1).
func (p ExecParams) Selector() (*string, *int) { return p.Context, p.Session }

// JobLaunch is what a detached exec returns: no output, just the handle.
type JobLaunch struct {
	JobID          string `json:"job_id"`
	PID            int    `json:"pid"`
	GuardianPID    int    `json:"guardian_pid,omitempty"`
	StartedAtUTC   string `json:"started_at_utc"`
	StartedAtLocal string `json:"started_at_local"`
	TZ             string `json:"tz"`
}

// JobStatusParams identifies one detached job.
type JobStatusParams struct {
	JobID string `json:"job_id"`
}

// JobStatusResult is read from the spool file, never from live memory, so it
// is answerable after the guardian has taken over or the agent restarted.
type JobStatusResult struct {
	JobID          string `json:"job_id"`
	Alive          bool   `json:"alive"`
	Phase          string `json:"phase"`
	PID            int    `json:"pid"`
	ExitCode       *int   `json:"exit_code,omitempty"`
	Signal         int    `json:"signal,omitempty"`
	LastLine       string `json:"last_line"`
	AgeS           int64  `json:"age_s"`
	StartedAtUTC   string `json:"started_at_utc"`
	StartedAtLocal string `json:"started_at_local"`
	TZ             string `json:"tz"`
	EndedAtUTC     string `json:"ended_at_utc,omitempty"`
	AgentLost      bool   `json:"agent_lost"`
	OnDeathRan    bool   `json:"on_death_ran"`
	OnDeathExit   *int   `json:"on_death_exit,omitempty"`
	OnDeathAtUTC  string `json:"on_death_at_utc,omitempty"`
	LogBytes      int64  `json:"log_bytes"`
}

// JobLogParams asks for the incremental tail of a job's output file.
type JobLogParams struct {
	JobID       string `json:"job_id"`
	SinceOffset int64  `json:"since_offset,omitempty"`
}

// JobLogResult carries the bytes after SinceOffset plus the next offset.
type JobLogResult struct {
	JobID      string `json:"job_id"`
	Offset     int64  `json:"offset"`
	NextOffset int64  `json:"next_offset"`
	Data       string `json:"data"`
	Closed     bool   `json:"closed"`
}

type ExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`

	// P8-03 (P8-02 §1.1/§1.2): the mandatory envelope fields, additive on the
	// existing body. DurationMs is measured monotonically; the wall-clock
	// stamps are declared with their zone, never inferred by the caller.
	StartedAtUTC   string `json:"started_at_utc"`
	StartedAtLocal string `json:"started_at_local"`
	TZ             string `json:"tz"`
	TZOffsetMin    int    `json:"tz_offset_min"`
	// Principal is who actually ran the command ("SYSTEM", "DOMAIN\user"),
	// read from the agent's own token — proof, not a claim about the request.
	Principal string `json:"principal"`
}

type FSParams struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Data   string `json:"data,omitempty"`   // base64 for writes
	Mode   string `json:"mode,omitempty"`   // octal string for writes
	From   string `json:"from,omitempty"`   // for moves
	To     string `json:"to,omitempty"`     // for moves

	// P8-05 integrity contract — all optional, additive; callers that do not
	// set them see the same behaviour they saw before.
	// ExpectedSize is a pointer so "not supplied" is distinguishable from an
	// explicit expected_size=0 (creating an empty file on purpose).
	ExpectedSize   *int64 `json:"expected_size,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
	// P43-05S: resume preflight may truncate a part that ran ahead of the
	// durable AckedOffset. Additive and optional; agents that do not know the
	// field ignore it and the server falls back to file_remove + restart at 0.
	TruncateTo *int64 `json:"truncate_to,omitempty"`
	// DeadlineMs bounds the fs-* call on the agent (default 30000, cap 120000).
	DeadlineMs int `json:"deadline_ms,omitempty"`
}

type FSEntry struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime int64  `json:"mod_time"`
	IsDir   bool   `json:"is_dir"`
}

type FSListResult struct {
	Entries []FSEntry `json:"entries"`
	// Count is len(Entries): a caller must not have to trust the array it
	// received as proof the listing was complete.
	Count int `json:"count"`
	// P8-06 (P8-02 §4.1): every fs-* response proves what it conveys.
	// EntryCount is the same number under the name the contract uses for
	// listings (a listing has no `size`).
	EntryCount int `json:"entry_count"`
	// Sha256 covers the canonical JSON of Entries; Sha256Scope declares that.
	Sha256      string `json:"sha256"`
	Sha256Scope string `json:"sha256_scope"`
}

type FSStatResult struct {
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime int64  `json:"mod_time"`
	IsDir   bool   `json:"is_dir"`
	Exists  bool   `json:"exists"`
	// P8-06 (P8-02 §4.1): the digest covers the canonical JSON of this record
	// (fs-stat conveys metadata, not file bytes); scope names that.
	Sha256      string `json:"sha256"`
	Sha256Scope string `json:"sha256_scope"`
}

// FSReadResult carries the integrity of the window that was actually returned.
// Size is the returned window length; TotalSize is the file's size on disk, so
// a caller can tell a full read from a truncated one without guessing.
type FSReadResult struct {
	Data      string `json:"data"` // base64
	Size      int64  `json:"size"`
	TotalSize int64  `json:"total_size"`
	Offset    int    `json:"offset"`
	Truncated bool   `json:"truncated"`
	Sha256    string `json:"sha256"` // lowercase hex of the returned window
	Encoding  string `json:"encoding"`
	// P8-06 (P8-02 §4.1/§4.3.1): scope names what Sha256 covers, and
	// NextOffset is the byte to continue from. It is always present (equal to
	// offset+size) so a tailer never has to derive it; when Truncated is true
	// it is the only correct continuation point.
	Sha256Scope string `json:"sha256_scope"`
	NextOffset  int64  `json:"next_offset"`
}

// FSWriteResult carries the post-write proof: size and digest are read back
// from disk after the write, never copied from the request.
type FSWriteResult struct {
	Written  int    `json:"written"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Sha256   string `json:"sha256"`
	Verified bool   `json:"verified"`
	// P8-06 (P8-02 §4.1): scope of Sha256. The write path digests the file on
	// disk after the write, so the honest scope is "file", never "window".
	Sha256Scope string `json:"sha256_scope"`
}

type FSDeleteResult struct {
	Deleted bool   `json:"deleted"`
	Path    string `json:"path"`
}

type FSMoveResult struct {
	Moved bool   `json:"moved"`
	From  string `json:"from"`
	To    string `json:"to"`
}

type FSMkdirResult struct {
	Created bool   `json:"created"`
	Path    string `json:"path"`
}

type FSHashResult struct {
	Path string `json:"path"`
	Hash string `json:"sha256"`
	Size int64  `json:"size"`
	// P8-06 (P8-02 §4.1): this digest is the whole file.
	Sha256Scope string `json:"sha256_scope"`
}

type ScreenParams struct {
	Display int `json:"display,omitempty"`
	Quality int `json:"quality,omitempty"`

	// P13-01: selector + the P6 capture keys the §5.5 allow-list names. The
	// fields exist so a caller that sends them is not silently mis-read as
	// something else; the capture backends that honour window/rect/format/
	// hash_only are a later unit (contract §11 P6).
	Context  *string `json:"context,omitempty"`
	Session  *int    `json:"session,omitempty"`
	Window   string  `json:"window,omitempty"`
	Rect     *Rect   `json:"rect,omitempty"`
	Format   string  `json:"format,omitempty"`
	HashOnly bool    `json:"hash_only,omitempty"`
	Since    string  `json:"since,omitempty"`
}

// Rect is a capture region in context pixels.
type Rect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// Selector implements SelectorCarrier.
func (p ScreenParams) Selector() (*string, *int) { return p.Context, p.Session }


type ScreenRegionParams struct {
	X       int `json:"x"`
	Y       int `json:"y"`
	Width   int `json:"width"`
	Height  int `json:"height"`
	Display int `json:"display,omitempty"`
}

type CaptureResult struct {
	Format    string `json:"format"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Data      string `json:"data"` // base64
	SizeBytes int64  `json:"size_bytes"`
}

// P14-03 (contract P10-07 v3.1 §10): the capture `data` object.
//
// Three corrections this type encodes rather than leaves to a backend:
//   - C-8: Data and SizeBytes are ABSENT when hash_only:true. `omitempty` on
//     both is what makes the key disappear; a `""` or `null` placeholder is the
//     defect, and the test asserts key absence, not an empty value.
//   - C-5: `window` is a string (the §4 xid shape), echoed in Target.
//   - §10: `changed` is a pointer so "no baseline" serialises as JSON null —
//     distinguishable from false, which is a real comparison result.
//
// Hash covers the DECODED RGBA8 pixels (stride-normalised to width*4), never
// the encoded file: re-encoding the same pixels as jpeg must not change it.
type CaptureTarget struct {
	Kind   string    `json:"kind"` // screen | window | region
	Window string    `json:"window,omitempty"`
	IDKind string    `json:"id_kind,omitempty"`
	Rect   *Rect     `json:"rect,omitempty"`
}

type CaptureV1Result struct {
	ContextRef UITreeContextRef `json:"context_ref"`
	Target     CaptureTarget    `json:"target"`
	Format     string           `json:"format"`
	Width      int              `json:"width"`
	Height     int              `json:"height"`
	Hash       string           `json:"hash"`
	Changed    *bool            `json:"changed"`
	Baseline   string           `json:"baseline"`
	Source     string           `json:"source"`
	Units      string           `json:"units"`
	DPIScale   float64          `json:"dpi_scale"`
	// Absent, not empty, when hash_only:true (C-8).
	Data      string                 `json:"data,omitempty"`
	SizeBytes int64                  `json:"size_bytes,omitempty"`
	Detail    map[string]interface{} `json:"detail,omitempty"`
}

// §10 source labels: how the pixels were obtained. window_direct is
// occlusion-independent by construction (the window's own drawable);
// screen_region is lifted from the screen, so occlusion affects it.
const (
	CaptureSourceWindowDirect = "window_direct"
	CaptureSourceScreenRegion = "screen_region"
	CaptureSourceCompositor   = "compositor"

	CaptureUnitsX11 = "px"

	// CaptureMaxPixels is the §10 cost guard: 4K, 8_294_400 px. One pixel more
	// is REGION_TOO_LARGE; a silent downscale is a second truth and is not
	// permitted.
	CaptureMaxPixels = 8294400
	ReasonRegionTooLarge = "REGION_TOO_LARGE"
	ReasonConsentRequired = "CONSENT_REQUIRED"

	// §11's 501 reason for a primitive this build cannot obtain *here* — the
	// surface is not exposed to it (a Wayland seat with no per-window cast, a
	// composited window whose pixels live in the compositor's pixmap). Distinct
	// from NO_BACKEND (no implementation at all) and from a 500 that tells the
	// operator the agent broke.
	ReasonNotExposed = "NOT_EXPOSED"
)

type ScreenInfo struct {
	Displays []DisplayInfo `json:"displays"`
}

type DisplayInfo struct {
	ID        int  `json:"id"`
	Width     int  `json:"width"`
	Height    int  `json:"height"`
	Scale     float64 `json:"scale"`
	IsPrimary bool   `json:"is_primary"`
}

type ScreenStreamParams struct {
	Display int `json:"display,omitempty"`
	FPS     int `json:"fps,omitempty"`
	Quality int `json:"quality,omitempty"`

	// P13-01: the stream is bound to the selected context at start (§5.6).
	Context *string `json:"context,omitempty"`
	Session *int    `json:"session,omitempty"`
}

// Selector implements SelectorCarrier.
func (p ScreenStreamParams) Selector() (*string, *int) { return p.Context, p.Session }

// Sensor subsystem (v1.14.0) parameter types.

// SensorReadParams is sent Server → Agent for TypeSensorRead. The sensor
// name is the canonical key (e.g. "memory_stats", "network_interfaces").
// The Args map carries sensor-specific parameters (e.g. {"path": "/"} for
// disk_usage). Args is intentionally typed as map[string]string to keep the
// wire format simple; sensors that need structured args should JSON-encode
// them and decode on the agent.
type SensorReadParams struct {
	Name string            `json:"name"`
	Args map[string]string `json:"args,omitempty"`
}

// SensorResult is sent Agent → Server for TypeSensorResult. Payload is
// sensor-specific JSON; the server treats it opaquely and may re-emit it as
// part of a flow step or agent survey event.
type SensorResult struct {
	Name      string          `json:"name"`
	Payload   json.RawMessage `json:"payload"`
	Timestamp time.Time       `json:"timestamp"`
	Duration  int64           `json:"duration_us"`
}

// SensorInfo is one entry in the SensorList response. Sensors advertise
// their name, category, and a brief description so the server can render
// them in the UI without hard-coding the list.
type SensorInfo struct {
	Name        string `json:"name"`
	Category    string `json:"category"` // "process" | "filesystem" | "network" | "time" | "agent"
	Description string `json:"description"`
}

// SensorListResult is sent Agent → Server for TypeSensorList.
type SensorListResult struct {
	Sensors []SensorInfo `json:"sensors"`
}

// SensorError is sent Agent → Server for TypeSensorError. The server
// surfaces this to the operator via the API response and the audit log.
type SensorError struct {
	Name    string `json:"name"`
	Message string `json:"message"`
}

type ScreenStreamStartResult struct {
	StreamID string `json:"stream_id"`
	Port     int    `json:"port,omitempty"`
}

type ScreenStreamStopParams struct {
	StreamID string `json:"stream_id"`

	// P13-01: accepted by the allow-list only so they can be refused
	// (CONTEXT_NOT_ACCEPTED) — a stream is stopped by its id, never by a context.
	Context *string `json:"context,omitempty"`
	Session *int    `json:"session,omitempty"`
}

// Selector implements SelectorCarrier.
func (p ScreenStreamStopParams) Selector() (*string, *int) { return p.Context, p.Session }

// StreamDataParams carries a single video frame from agent to server during
// screen streaming. Each frame is a base64-encoded JPEG image.
type StreamDataParams struct {
	StreamID string `json:"stream_id"`
	Frame    string `json:"frame"`       // base64 JPEG
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	SeqNum   int    `json:"seq_num"`     // monotonically increasing frame number
	Timestamp int64 `json:"timestamp"`   // Unix millisecond timestamp
}

type InputParams struct {
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
	Button string `json:"button,omitempty"` // left, right, middle
	Text   string `json:"text,omitempty"`
	Key    string `json:"key,omitempty"`
	Keys   []string `json:"keys,omitempty"`

	// P13-01 (§5.5 rows 7/10/11/12): the keys the per-route allow-list names.
	// Four routes share this type, which is exactly why a strict decode alone
	// is not enough — only the route's own allow-list catches a field that is
	// known to the type and wrong for the route.
	Count  int    `json:"count,omitempty"`
	Window string `json:"window,omitempty"`
	Focus  bool   `json:"focus,omitempty"`
	// Encoding is accepted on text-input only (§5.5 row 12); the allow-list is
	// what keeps it off pointer-click/key-*, which share this type.
	Encoding string `json:"encoding,omitempty"`

	Context *string `json:"context,omitempty"`
	Session *int    `json:"session,omitempty"`
}

// Selector implements SelectorCarrier.
func (p InputParams) Selector() (*string, *int) { return p.Context, p.Session }

// Point is one coordinate pair in the §5.5 pointer rows.
type Point struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// PointerMoveParams is §5.5 row 6: hover is a move, never a click.
type PointerMoveParams struct {
	Context *string `json:"context,omitempty"`
	Session *int    `json:"session,omitempty"`
	X       int     `json:"x"`
	Y       int     `json:"y"`
	Window  string  `json:"window,omitempty"`
}

// Selector implements SelectorCarrier.
func (p PointerMoveParams) Selector() (*string, *int) { return p.Context, p.Session }

// PointerScrollParams is §5.5 row 8. Delta is in wheel units; unit is the
// backend's unit name ("line" | "page" | "pixel") as the platform reports it.
type PointerScrollParams struct {
	Context *string `json:"context,omitempty"`
	Session *int    `json:"session,omitempty"`
	X       int     `json:"x,omitempty"`
	Y       int     `json:"y,omitempty"`
	Delta   int     `json:"delta"`
	Unit    string  `json:"unit,omitempty"`
	Window  string  `json:"window,omitempty"`
}

// Selector implements SelectorCarrier.
func (p PointerScrollParams) Selector() (*string, *int) { return p.Context, p.Session }

// PointerDragParams is §5.5 row 9: from → to with an explicit button.
type PointerDragParams struct {
	Context    *string `json:"context,omitempty"`
	Session    *int    `json:"session,omitempty"`
	From       *Point  `json:"from"`
	To         *Point  `json:"to"`
	Button     string  `json:"button,omitempty"`
	DurationMS int     `json:"duration_ms,omitempty"`
	Steps      int     `json:"steps,omitempty"`
	Window     string  `json:"window,omitempty"`
}

// Selector implements SelectorCarrier.
func (p PointerDragParams) Selector() (*string, *int) { return p.Context, p.Session }

// UITreeParams is §5.5 row 13. VisibleOnly is a pointer so "absent" (default
// true) and "explicitly false" are distinguishable.
type UITreeParams struct {
	Context     *string `json:"context,omitempty"`
	Session     *int    `json:"session,omitempty"`
	VisibleOnly *bool   `json:"visible_only,omitempty"`
	Window      string  `json:"window,omitempty"`
	Max         int     `json:"max,omitempty"`
}

// Selector implements SelectorCarrier.
func (p UITreeParams) Selector() (*string, *int) { return p.Context, p.Session }

// UIWindowParams is §5.5 row 14: one action on one window id.
type UIWindowParams struct {
	Context *string `json:"context,omitempty"`
	Session *int    `json:"session,omitempty"`
	Window  string  `json:"window"`
	Action  string  `json:"action"`
	X       int     `json:"x,omitempty"`
	Y       int     `json:"y,omitempty"`
	W       int     `json:"w,omitempty"`
	H       int     `json:"h,omitempty"`
}

// Selector implements SelectorCarrier.
func (p UIWindowParams) Selector() (*string, *int) { return p.Context, p.Session }

type InputResult struct {
	Success bool `json:"success"`
}

type HealthResult struct {
	AgentVersion   string  `json:"agent_version"`
	Hostname       string  `json:"hostname"`
	OS             string  `json:"os"`
	Arch           string  `json:"arch"`
	UptimeSeconds  int64   `json:"uptime_seconds"`
	Mode           string  `json:"mode"`
	ConnectedSince string  `json:"connected_since"`
	// Capabilities the agent advertises (audit F6 — lets the server refresh
	// the persisted capability set from health reports as well as registration).
	Capabilities []string `json:"capabilities,omitempty"`
	// Resource usage (populated by agents that report it; zero = not reported).
	CPUPercent float64 `json:"cpu_percent,omitempty"`
	MemoryMB   float64 `json:"memory_mb,omitempty"`
	DiskFreeMB float64 `json:"disk_free_mb,omitempty"`
}

type ProcessInfo struct {
	PID        int     `json:"pid"`
	Name       string  `json:"name"`
	CPUPercent float64 `json:"cpu_percent"`
	MemoryMB   float64 `json:"memory_mb"`
}

type ProcessListResult struct {
	Processes []ProcessInfo `json:"processes"`
}

type TaskStopParams struct {
	PID    int `json:"pid"`
	Signal int `json:"signal,omitempty"`
}

type TaskStopResult struct {
	Killed bool `json:"killed"`
	PID    int  `json:"pid"`
}

type OpenURLParams struct {
	URL string `json:"url"`
}

type NotifyParams struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Icon  string `json:"icon,omitempty"`
}

type ClipboardResult struct {
	Text string `json:"text"`
}

type ClipboardWriteParams struct {
	Text string `json:"text"`
}

type TokenRotateParams struct {
	NewToken string    `json:"new_token"`
	Expiry   time.Time `json:"expiry,omitempty"` // zero = no expiry
}

// TokenRotateResult is the agent's response confirming a token rotation.
type TokenRotateResult struct {
	Rotated  bool   `json:"rotated"`
	NewToken string `json:"new_token,omitempty"` // echo back for confirmation
}

// TunnelParams opens a TCP tunnel from the agent to a target host:port.
// The server creates a local TCP listener; connections to it are relayed
// through the WebSocket to the agent, which connects to the target.
type TunnelParams struct {
	TargetHost string `json:"target_host"` // e.g. "127.0.0.1"
	TargetPort int    `json:"target_port"` // e.g. 1234
	ListenPort int    `json:"listen_port,omitempty"` // server-side listen port (0 = auto)
}

// TunnelProbeParams asks the agent to open one TCP connection to
// target_host:target_port and close it again. Its sole purpose is to let a
// create call fail before a listen port is published.
type TunnelProbeParams struct {
	TunnelID   string `json:"tunnel_id"`
	TargetHost string `json:"target_host"`
	TargetPort int    `json:"target_port"`
}

// TunnelProbeResult is the agent's bind confirmation: it reached the target.
type TunnelProbeResult struct {
	TunnelID string `json:"tunnel_id"`
	Target   string `json:"target"`
	Ready    bool   `json:"ready"`
}

// TunnelLoopbackResult is the server's own proof that the port it is about to
// publish accepts connections: the server dialled it and measured the
// handshake time. A port this process cannot dial is not a working tunnel.
type TunnelLoopbackResult struct {
	OK        bool  `json:"ok"`
	LatencyMS int64 `json:"latency_ms"`
}

// TunnelOpenResult is the create response. ListenPort and TunnelID are the
// pre-existing contract and keep their names and meaning. Verified is true
// only when BOTH proofs passed (the agent reached the target and the server
// dialled the published port). A failed create carries none of these fields:
// its error envelope has no listen_port key at all — absence is the contract.
type TunnelOpenResult struct {
	ListenPort int                   `json:"listen_port"`
	TunnelID   string                `json:"tunnel_id"`
	Verified   bool                  `json:"verified"`
	Loopback   *TunnelLoopbackResult `json:"loopback,omitempty"`
}

type TunnelDataParams struct {
	TunnelID  string `json:"tunnel_id"`
	Direction string `json:"direction"` // "client→target" or "target→client"
	Data      string `json:"data"`      // base64
}

type TunnelCloseParams struct {
	TunnelID string `json:"tunnel_id"`
}

// SniffParams starts a traffic sniffer that connects to target and relays
// all traffic, capturing it for inspection. Similar to tunnel but with logging.
type SniffParams struct {
	TargetHost string `json:"target_host"`
	TargetPort int    `json:"target_port"`
	Duration   int    `json:"duration,omitempty"` // seconds, 0 = until stopped
}

type SniffStartResult struct {
	SniffID  string `json:"sniff_id"`
	Captures int    `json:"captures"` // number of frames captured
}

// MitmStartParams starts a MITM TCP proxy on the agent.
type MitmStartParams struct {
	ListenAddr string `json:"listen_addr"` // e.g. "127.0.0.3:1516"
	TargetAddr string `json:"target_addr"` // e.g. "127.0.0.1:1516"
	LogPath    string `json:"log_path"`    // e.g. "C:\	emp\\mitm-traffic.log"
	ReuseAddr  bool   `json:"reuse_addr,omitempty"` // use SO_REUSEADDR (Windows)
}

type MitmStartResult struct {
	MitmID     string `json:"mitm_id"`
	ListenAddr string `json:"listen_addr"`
}

type MitmStopParams struct {
	MitmID string `json:"mitm_id"`
}

type MitmTrafficResult struct {
	MitmID    string `json:"mitm_id"`
	Traffic   string `json:"traffic"`    // full hex log content
	Size      int    `json:"size"`
	Entries   int    `json:"entries"`    // number of C->T / T->C entries
}

// --- Debugger params/results ---

type DebugAttachParams struct {
	PID         int    `json:"pid"`
	ProcessName string `json:"process_name,omitempty"` // alternative: find by name
}

type DebugAttachResult struct {
	DebugID  string `json:"debug_id"`
	PID      int    `json:"pid"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	BaseAddr uint64 `json:"base_addr"`
}

type DebugReadMemParams struct {
	DebugID string `json:"debug_id"`
	Address uint64 `json:"address"`
	Size    int    `json:"size"`
}

type DebugReadMemResult struct {
	Data    string `json:"data"`     // base64 encoded
	HexData string `json:"hex_data"` // hex string for readability
	Size    int    `json:"size"`
	Address uint64 `json:"address"`
}

type DebugModulesParams struct {
	DebugID string `json:"debug_id"`
}

type DebugModuleInfo struct {
	Name     string `json:"name"`
	BaseAddr uint64 `json:"base_addr"`
	Size     int    `json:"size"`
	Path     string `json:"path"`
}

type DebugModulesResult struct {
	Modules []DebugModuleInfo `json:"modules"`
}

type DebugMemQueryParams struct {
	DebugID string `json:"debug_id"`
	Address uint64 `json:"address"`
}

type DebugMemRegion struct {
	BaseAddress uint64 `json:"base_address"`
	Size        uint64 `json:"size"`
	State       uint32 `json:"state"`
	Protect     uint32 `json:"protect"`
	Type        uint32 `json:"type"`
}

type DebugMemQueryResult struct {
	Region DebugMemRegion `json:"region"`
}

type DebugDetachParams struct {
	DebugID string `json:"debug_id"`
}

// ProcStartParams starts a process on the agent.
type ProcStartParams struct {
	Command string            `json:"command"`
	WorkDir string            `json:"workdir,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Background bool           `json:"background,omitempty"` // don't wait for completion
}

type ProcStartResult struct {
	PID      int    `json:"pid,omitempty"`
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	ExitCode int    `json:"exit_code"`
}

// AgentUpdateParams tells the agent to download and start a new version of itself.
// The agent downloads the binary from the server's /download/ endpoint, verifies
// its SHA256, renames the current binary as backup, writes the new binary, starts
// it as a new process, and reports its own PID back so the server can kill it
// once the new agent connects.
//
// If WSPath is set, the agent uses that pre-staged local path on the agent's
// filesystem (delivered via WS-based file_save chunks from the server) instead of
// HTTP-downloading. This works for agents behind firewalls that block outbound
// HTTP but allow the WS tunnel.
type AgentUpdateParams struct {
	DownloadURL string `json:"download_url,omitempty"` // e.g. "http://server:80/download/PROBE_v9.exe"
	Filename    string `json:"filename,omitempty"`     // e.g. "PROBE_v9.exe" — target name on agent
	WSPath      string `json:"ws_path,omitempty"`      // if set, use this pre-staged local file instead of HTTP
	SHA256      string `json:"sha256"`                 // expected hash of the binary
	Version     string `json:"version,omitempty"`      // new version label (for logging)
}

// AgentUpdateResult is sent back to the server after the agent has successfully
// started the new binary. OldPID is the PID of the current (soon-to-be-killed)
// process. NewPID is the PID of the newly started process.
type AgentUpdateResult struct {
	Success  bool   `json:"success"`
	OldPID   int    `json:"old_pid"`
	NewPID   int    `json:"new_pid"`
	Message  string `json:"message,omitempty"`
}

// --- Phase 7: New capability params/results ---

// Socks5StartParams starts a SOCKS5 proxy on the agent.
type Socks5StartParams struct {
	ListenAddr string `json:"listen_addr"`           // e.g. "127.0.0.1:1080"
	TargetHost string `json:"target_host,omitempty"`  // optional: fixed target (proxy mode if empty)
}

type Socks5StartResult struct {
	Socks5ID   string `json:"socks5_id"`
	ListenAddr string `json:"listen_addr"`
}

type Socks5StopParams struct {
	Socks5ID string `json:"socks5_id"`
}

// PortForwardParams configures a port forward.
type PortForwardParams struct {
	LocalPort  int    `json:"local_port"`
	RemoteHost string `json:"remote_host"`
	RemotePort int    `json:"remote_port"`
	Direction  string `json:"direction"` // "forward" or "reverse"
}

type PortForwardResult struct {
	ForwardID  string `json:"forward_id"`
	LocalPort  int    `json:"local_port"`
	RemoteHost string `json:"remote_host"`
	RemotePort int    `json:"remote_port"`
	Direction  string `json:"direction"`
}

// PortScanParams specifies a port scan request.
type PortScanParams struct {
	Host    string `json:"host"`
	Ports   []int  `json:"ports"`
	Timeout int    `json:"timeout,omitempty"` // milliseconds per port, default 1000
}

// PortScanEntry represents the result of scanning one port.
type PortScanEntry struct {
	Port   int    `json:"port"`
	State  string `json:"state"`  // "open", "closed", "filtered"
	Banner string `json:"banner,omitempty"` // optional service banner
}

type PortScanResult struct {
	Host   string          `json:"host"`
	Open   []int           `json:"open"`
	Results []PortScanEntry `json:"results"`
}

// NetConnectionEntry represents a single network connection.
type NetConnectionEntry struct {
	Protocol      string `json:"protocol"`       // "tcp" or "udp"
	LocalAddress  string `json:"local_address"`
	LocalPort     int    `json:"local_port"`
	RemoteAddress string `json:"remote_address"`
	RemotePort    int    `json:"remote_port"`
	State         string `json:"state"`          // e.g. "ESTABLISHED", "LISTEN", ""
	PID           int    `json:"pid,omitempty"`
}

type NetConnectionsResult struct {
	Connections []NetConnectionEntry `json:"connections"`
}

// AutostartParams configures an autostart registration.
type AutostartParams struct {
	Method       string `json:"method"`        // "registry", "scheduled_task", "launchd", "systemd"
	CommandPath  string `json:"command_path"`  // path to the executable
	Name         string `json:"name"`          // name for the autostart entry
}

type AutostartResult struct {
	Enabled  bool   `json:"enabled"`
	Method   string `json:"method,omitempty"`
	Name     string `json:"name,omitempty"`
	Message  string `json:"message,omitempty"`
}

// FileSearchParams specifies a file search request.
type FileSearchParams struct {
	RootPath   string `json:"root_path"`
	Pattern    string `json:"pattern"`     // glob pattern, e.g. "*.log"
	MaxResults int    `json:"max_results,omitempty"` // 0 = unlimited
}

type FileSearchResult struct {
	RootPath string   `json:"root_path"`
	Pattern  string   `json:"pattern"`
	Matches  []string `json:"matches"`
	Count    int      `json:"count"`
}

// SysInfoResult contains detailed system information.
type SysInfoResult struct {
	Hostname        string           `json:"hostname"`
	OS              string           `json:"os"`
	Arch            string           `json:"arch"`
	NumCPU          int              `json:"num_cpu"`
	GoVersion       string           `json:"go_version"`
	Memory          SysMemInfo       `json:"memory"`
	Disk            []SysDiskInfo    `json:"disk"`
	Network         []SysNetInfo     `json:"network"`
	UptimeSeconds   int64            `json:"uptime_seconds"`
	BootTime        string           `json:"boot_time,omitempty"`
}

type SysMemInfo struct {
	TotalBytes uint64 `json:"total_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	UsedBytes  uint64 `json:"used_bytes"`
}

type SysDiskInfo struct {
	Path        string `json:"path"`
	TotalBytes  uint64 `json:"total_bytes"`
	FreeBytes   uint64 `json:"free_bytes"`
	UsedBytes   uint64 `json:"used_bytes"`
}

type SysNetInfo struct {
	Name        string   `json:"name"`
	IPAddresses []string `json:"ip_addresses"`
	MAC         string   `json:"mac,omitempty"`
	Up          bool     `json:"up"`
}

// NewError creates an error envelope.
func NewError(id string, code string, message string) Envelope {
	return Envelope{
		ID:   id,
		Type: TypeError,
		Error: &ErrorInfo{
			Code:    code,
			Message: message,
		},
	}
}

// NewErrorDetail creates a typed error envelope carrying structured evidence
// (e.g. the observed principal of a refused exec). The Detail map is additive
// on the wire: callers that read only Code/Message are unaffected.
func NewErrorDetail(id string, code string, message string, detail map[string]interface{}) Envelope {
	return Envelope{
		ID:   id,
		Type: TypeError,
		Error: &ErrorInfo{
			Code:    code,
			Message: message,
			Detail:  detail,
		},
	}
}

// NewPing creates a ping message.
func NewPing() Envelope {
	return Envelope{ID: fmt.Sprintf("ping-%d", nowMillis()), Type: TypePing}
}

// NewPong creates a pong message.
func NewPong(id string) Envelope {
	return Envelope{ID: id, Type: TypePong}
}

// NewResult creates a result envelope with marshalled result.
func NewResult(id string, resultType string, result interface{}) Envelope {
	data, err := json.Marshal(result)
	if err != nil {
		return NewError(id, ErrInternal, fmt.Sprintf("failed to marshal result: %v", err))
	}
	return Envelope{
		ID:     id,
		Type:   resultType,
		Result: data,
	}
}

// ParseCommand parses a command envelope's params into a typed struct.
func ParseCommand[T any](env Envelope) (T, error) {
	var params T
	if err := json.Unmarshal(env.Params, &params); err != nil {
		return params, fmt.Errorf("parse params: %w", err)
	}
	return params, nil
}

func nowMillis() int64 {
	return time.Now().UnixMilli()
}