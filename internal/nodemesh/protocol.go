package nodemesh

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"

	"github.com/TyrantLucifer/axon/internal/core"
)

const (
	OpPing         = "ping"
	OpFSDirs       = "fs.dirs"
	OpFSRead       = "fs.read"
	OpExec         = "exec"
	OpPTY          = "pty"
	OpWorkerRun    = "worker.run"
	OpSyncSessions = "sync.sessions"
)

const (
	PTYFrameData   byte = 0x01
	PTYFrameResize byte = 0x02
	PTYFrameExit   byte = 0x03
)

// EventWorkerNativeSession is emitted over a remote worker yamux stream whenever the underlying
// CLI driver discovers or updates the native session/thread/conversation ID for multi-turn resume.
const EventWorkerNativeSession core.EventType = "worker.native_session"

// NativeSessionPayload is the JSON payload for EventWorkerNativeSession frames.
type NativeSessionPayload struct {
	NativeSessionID string `json:"native_session_id"`
}

// ExtractNativeSessionID returns the discovered native session ID from an EventWorkerNativeSession event.
func ExtractNativeSessionID(ev core.CanonicalEvent) (string, bool) {
	if ev.Type != EventWorkerNativeSession || len(ev.Payload) == 0 {
		return "", false
	}
	var p NativeSessionPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil || p.NativeSessionID == "" {
		return "", false
	}
	return p.NativeSessionID, true
}

// NodeHello is sent as the very first WebSocket text/JSON handshake message from a connecting node agent
// before upgrading the underlying connection into a yamux multiplexed session.
type NodeHello struct {
	NodeID         string   `json:"node_id"`
	Name           string   `json:"name"`
	Hostname       string   `json:"hostname"`
	OS             string   `json:"os"`
	Arch           string   `json:"arch"`
	HomeDir        string   `json:"home_dir"`
	DefaultWorkdir string   `json:"default_workdir"`
	Workers        []string `json:"workers"`
	DesktopApps    []string `json:"desktop_apps,omitempty"`
	Tags           []string `json:"tags,omitempty"`
}

// StreamRequest is the length-prefixed JSON header sent by axond when opening a new yamux stream.
type StreamRequest struct {
	Op       string                `json:"op"`
	Path     string                `json:"path,omitempty"`
	Query    string                `json:"query,omitempty"`
	MaxBytes int64                 `json:"max_bytes,omitempty"`
	Exec     *core.NodeExecRequest `json:"exec,omitempty"`
	PTY      *PTYOpenReq           `json:"pty,omitempty"`
	Worker   *RemoteWorkerReq      `json:"worker,omitempty"`
	Sync     *SyncSessionsReq      `json:"sync,omitempty"`
}

type SyncSessionsReq struct {
	Force bool `json:"force,omitempty"`
}

type PTYOpenReq struct {
	Workdir string `json:"workdir,omitempty"`
	Cols    uint16 `json:"cols,omitempty"`
	Rows    uint16 `json:"rows,omitempty"`
}

type RemoteWorkerReq struct {
	SessionID       string   `json:"session_id"`
	AdapterName     string   `json:"adapter_name"`
	Workdir         string   `json:"workdir,omitempty"`
	ExtraDirs       []string `json:"extra_dirs,omitempty"`
	Model           string   `json:"model,omitempty"`
	ThinkingLevel   string   `json:"thinking_level,omitempty"`
	NativeSessionID string   `json:"native_session_id,omitempty"`
	HandoffContext  string   `json:"handoff_context,omitempty"`
	Zone            string   `json:"zone,omitempty"`
	ExtraEnv        []string `json:"extra_env,omitempty"`
	Prompt          string   `json:"prompt"`
}

type StreamResponse struct {
	OK              bool            `json:"ok"`
	Error           string          `json:"error,omitempty"`
	Workers         []string        `json:"workers,omitempty"`
	DesktopApps     []string        `json:"desktop_apps,omitempty"`
	NativeSessionID string          `json:"native_session_id,omitempty"`
	Data            json.RawMessage `json:"data,omitempty"`
}

const maxFrameBytes = 16 << 20 // 16 MiB safety bound

func writeJSONFrame(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeRawFrame(w, raw)
}

func readJSONFrame(r io.Reader, dst any) error {
	raw, err := readRawFrame(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func writeRawFrame(w io.Writer, data []byte) error {
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(data)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	_, err := w.Write(data)
	return err
}

func readRawFrame(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > maxFrameBytes {
		return nil, fmt.Errorf("frame too large: %d bytes", n)
	}
	if n == 0 {
		return nil, nil
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// WritePTYFrame writes a typed PTY control/data frame over a yamux stream.
func WritePTYFrame(w io.Writer, frameType byte, payload []byte) error {
	buf := make([]byte, 1+len(payload))
	buf[0] = frameType
	copy(buf[1:], payload)
	return writeRawFrame(w, buf)
}

// ReadPTYFrame reads a typed PTY control/data frame from a yamux stream.
func ReadPTYFrame(r io.Reader) (byte, []byte, error) {
	raw, err := readRawFrame(r)
	if err != nil {
		return 0, nil, err
	}
	if len(raw) == 0 {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return raw[0], raw[1:], nil
}

// EncodePTYResize encodes cols & rows as 4 big-endian bytes.
func EncodePTYResize(cols, rows uint16) []byte {
	var b [4]byte
	binary.BigEndian.PutUint16(b[0:2], cols)
	binary.BigEndian.PutUint16(b[2:4], rows)
	return b[:]
}

// DecodePTYResize decodes cols & rows from a 4-byte resize frame payload.
func DecodePTYResize(b []byte) (cols, rows uint16, ok bool) {
	if len(b) < 4 {
		return 0, 0, false
	}
	return binary.BigEndian.Uint16(b[0:2]), binary.BigEndian.Uint16(b[2:4]), true
}
