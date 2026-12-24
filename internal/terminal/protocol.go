// Package terminal is the browser facing half of the terminal stream: the stream
// protocol, per frame input authorization, the single writer epoch, flow
// control and the bounded buffers (§6.2, §6.4 of the implementation plan).
//
// It never decides whether work is done: the four kinds of facts are recorded
// next to each other and none of them is derived from another. A terminal is
// only ever reachable through a Source; a build with no source wired refuses
// every request instead of pretending a terminal exists.
package terminal

import (
	"encoding/json"
	"errors"
)

// Limits and initial values from §6.2. They are deliberately small enough that
// a stopped consumer cannot grow a buffer without bound.
const (
	// InitialCreditBytes is the node side credit of a fresh attachment.
	InitialCreditBytes = 256 * 1024
	// QueueHighWater is the per connection output that may wait unsent before
	// the bridge stops pulling from the source.
	QueueHighWater = 512 * 1024
	// QueueHardCap bounds what a session retains. A consumer that falls further
	// behind loses its attachment and gets a fresh screen instead of a backlog.
	QueueHardCap = 4 * 1024 * 1024
	// MaxInputBytes is the largest single input or paste frame (§6.2).
	MaxInputBytes = 64 * 1024
	// MaxInputRateBytes bounds input per second per connection.
	MaxInputRateBytes = 256 * 1024
	// MaxChunkBytes is what one data message carries at most.
	MaxChunkBytes = 32 * 1024
	// MaxScreenCols and MaxScreenRows bound a resize request.
	MaxScreenCols = 500
	MaxScreenRows = 300
	// MinScreenCols and MinScreenRows bound a resize request.
	MinScreenCols = 20
	MinScreenRows = 4
)

// Message types of the browser WebSocket. The bridge carries its own message
// types; a runtime frame is never forwarded verbatim.
const (
	// Server to browser.
	MsgAttached       = "attached"
	MsgScreen         = "screen"
	MsgData           = "data"
	MsgControlChanged = "control_changed"
	MsgFacts          = "facts"
	MsgClose          = "close"
	MsgError          = "error"

	// Browser to server.
	MsgConsumed  = "consumed"
	MsgInput     = "input"
	MsgAutoInput = "automatic_input"
	MsgResize    = "resize"
	MsgFocus     = "focus"
	MsgInterrupt = "interrupt"
)

// Attachment modes.
const (
	ModeObserve = "observe"
	ModeControl = "control"
)

// Reason a frame was refused. Each one names what was checked, so a refusal is
// never a bare "denied" (§6.4).
const (
	DenySessionEnded         = "session_ended"
	DenyNotOwner             = "not_owner"
	DenyServiceReadOnly      = "service_read_only"
	DenyNodeUntrusted        = "node_untrusted"
	DenySessionIsolated      = "session_isolated"
	DenyNotWriter            = "not_writer"
	DenyEpochRevoked         = "control_epoch_revoked"
	DenyControlExpired       = "control_expired"
	DenySessionRebound       = "session_rebound"
	// DenyExecutionStopped refuses input to a bound execution that was stopped
	// or cancelled: the run is no longer accepting work whoever holds control.
	DenyExecutionStopped = "execution_stopped"
	DenyProgramNotRunning    = "program_not_interactive"
	DenyInputTooLarge        = "input_too_large"
	DenyInputRateLimited     = "input_rate_limited"
	DenyAutoInputUnsupported = "automatic_input_unsupported"
	DenyResizeOutOfRange     = "resize_out_of_range"
	DenyObserveCannotWrite   = "observe_cannot_write"
	DenyUnknownMessage       = "unknown_message"
)

// DenyError is an input frame that did not pass authorization. It never carries
// the bytes of the frame: input is not logged anywhere.
type DenyError struct {
	Reason  string
	Message string
	// Forwarded is true when part of this connection's input had already
	// crossed to the node before the epoch changed. Bytes that already reached
	// the node cannot be recalled, and the boundary is shown rather than hidden.
	Forwarded bool
}

func (e *DenyError) Error() string { return e.Reason + ": " + e.Message }

// IsDeny reports whether err is an authorization refusal of an input frame.
func IsDeny(err error) bool {
	var d *DenyError
	return errors.As(err, &d)
}

func deny(reason, message string) *DenyError {
	return &DenyError{Reason: reason, Message: message}
}

// ErrNoSource means this build has no terminal source wired in. Every terminal
// request is refused with it instead of fabricating a terminal (§6, §8.2).
var ErrNoSource = errors.New("terminal: no terminal source is wired into this build")

// ErrSessionNotFound means the requested session is not offered by the source.
var ErrSessionNotFound = errors.New("terminal: session not found")

// ServerMessage is one message the bridge sends to the browser. `data` is raw
// bytes, base64 in JSON: the byte stream is handed to xterm in order and is
// never re-encoded at an arbitrary UTF-8 boundary.
type ServerMessage struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id,omitempty"`
	// ConnectionID identifies this attachment; a control frame has to present
	// the same value.
	ConnectionID string `json:"connection_id,omitempty"`
	// StreamEpoch names the terminal incarnation this attachment is bound to.
	StreamEpoch uint64 `json:"stream_epoch,omitempty"`
	// ControlEpoch is set on control_changed messages.
	ControlEpoch uint64 `json:"control_epoch,omitempty"`
	// Writable is set on control_changed messages.
	Writable bool   `json:"writable,omitempty"`
	Mode     string `json:"mode,omitempty"`
	// ControlExpiresAt bounds a control grant in UTC milliseconds.
	ControlExpiresAt int64  `json:"control_expires_at,omitempty"`
	Cols             int    `json:"cols,omitempty"`
	Rows             int    `json:"rows,omitempty"`
	CreditBytes      int    `json:"credit_bytes,omitempty"`
	Offset           int64  `json:"offset,omitempty"`
	Length           int    `json:"length,omitempty"`
	Data             []byte `json:"data,omitempty"`
	// HistoryMissing is true on a screen message that replaced a dropped
	// backlog: the redraw is current, the dropped history is not claimed.
	HistoryMissing bool       `json:"history_missing,omitempty"`
	Reason         string     `json:"reason,omitempty"`
	Code           string     `json:"code,omitempty"`
	Message        string     `json:"message,omitempty"`
	Facts          *FactsView `json:"facts,omitempty"`
}

// ClientMessage is one message the browser sends.
type ClientMessage struct {
	Type         string `json:"type"`
	SessionID    string `json:"session_id"`
	ConnectionID string `json:"connection_id"`
	StreamEpoch  uint64 `json:"stream_epoch"`
	ControlEpoch uint64 `json:"control_epoch"`
	// Bytes is how many output bytes the browser consumed and wrote into xterm.
	Bytes int `json:"bytes"`
	// Data is input or an automatic reply, base64 in JSON.
	Data    []byte `json:"data,omitempty"`
	Cols    int    `json:"cols,omitempty"`
	Rows    int    `json:"rows,omitempty"`
	Focused bool   `json:"focused,omitempty"`
}

// DecodeClientMessage parses one browser frame and bounds its size before
// anything else looks at it.
func DecodeClientMessage(body []byte) (ClientMessage, error) {
	var msg ClientMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		return msg, deny(DenyUnknownMessage, "消息不是合法的 JSON")
	}
	return msg, nil
}

// FactView is one kind of fact as the browser sees it: the status, where it
// came from, when it was observed and whether it still counts.
type FactView struct {
	Status      string `json:"status"`
	Reason      string `json:"reason,omitempty"`
	Source      string `json:"source,omitempty"`
	Incarnation string `json:"incarnation,omitempty"`
	ObservedAt  int64  `json:"observed_at,omitempty"`
	Stale       bool   `json:"stale"`
}

// FactsView carries all four kinds side by side. The connection, the process,
// the agent and the delivery are recorded separately and none is derived from
// another (§6.3).
type FactsView struct {
	Connection FactView `json:"connection"`
	Process    FactView `json:"process"`
	Agent      FactView `json:"agent"`
	Delivery   FactView `json:"delivery"`
}
