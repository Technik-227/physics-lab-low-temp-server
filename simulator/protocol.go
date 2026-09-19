// Package simulator implements the per-connection physics engines behind
// the lab WebSocket endpoints, plus the small amount of wire-protocol glue
// that lets a single generic connection handler in main.go drive any of
// them.
package simulator

import (
	"bytes"
	"encoding/json"
	"strings"
)

// LabSimulator is the contract every per-connection lab engine satisfies.
// main.go's WebSocket handler only ever talks to this interface, so one
// read/write pump can drive Thermal, Pressure, Field, Fluctuation, and
// YPrBCO alike.
//
// Implementations must be safe to use from a single goroutine only: the
// caller (the connection's own event loop) guarantees HandleMessage and
// Tick are never invoked concurrently for the same instance, and every
// connection gets its own LabSimulator, so no cross-connection state is
// ever shared.
type LabSimulator interface {
	// HandleMessage decodes and applies a single command received from a
	// client. msgType is the wire message's "type" field; raw is the full
	// original JSON message (so implementations can pull nested payloads
	// out via ExtractPayload). Implementations must tolerate malformed or
	// unknown input by ignoring it rather than panicking, since the wire
	// is untrusted.
	HandleMessage(msgType string, raw json.RawMessage)

	// Tick advances the simulator by dt seconds (invoked once per server
	// frame, nominally at 60Hz) and returns the value to send on the wire
	// this frame, plus whether it should be sent at all. The returned
	// frame is marshaled with encoding/json as-is, so each engine is free
	// to return either a flat struct (for hooks that expect the frame
	// fields at the top level) or an envelope such as StateEnvelope (for
	// hooks that switch on a "type" discriminator).
	Tick(dt float64) (frame any, send bool)
}

// commandEnvelope captures the two shapes a nested command payload can
// arrive in; see ExtractPayload.
type commandEnvelope struct {
	Data    json.RawMessage `json:"data"`
	Payload json.RawMessage `json:"payload"`
}

// ExtractPayload normalizes the two wire schemas used across the frontend
// hooks into the JSON object that should be decoded into a
// command-specific struct:
//
//	Schema A (envelope): {"type": "CMD_X", "data": {...}}
//	Schema A (envelope): {"type": "CMD_X", "payload": {...}}
//	Schema B (flat):     {"type": "CMD_X", "targetTK": 300, ...}
//
// For schema B the full raw message is returned, since json.Unmarshal
// into a struct silently ignores the extra "type" field. Malformed JSON
// is not an error here: it simply falls through to returning raw, and the
// caller's subsequent Unmarshal will fail safely and leave state
// unchanged.
func ExtractPayload(raw json.RawMessage) json.RawMessage {
	var env commandEnvelope
	_ = json.Unmarshal(raw, &env)

	if isPresentJSON(env.Data) {
		return env.Data
	}
	if isPresentJSON(env.Payload) {
		return env.Payload
	}
	return raw
}

func isPresentJSON(m json.RawMessage) bool {
	trimmed := bytes.TrimSpace(m)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// NormalizeCmdType makes command-type matching resilient to the two
// naming conventions seen across the frontend hooks (some prefix commands
// with "CMD_", e.g. "CMD_START_SWEEP", others don't, e.g. "START_SWEEP")
// and to case differences. Every engine's HandleMessage should switch on
// NormalizeCmdType(msgType) rather than the raw msgType.
func NormalizeCmdType(msgType string) string {
	upper := strings.ToUpper(strings.TrimSpace(msgType))
	return strings.TrimPrefix(upper, "CMD_")
}

// StateEnvelope is the {"type": ..., "data": ...} shape used by lab
// engines (e.g. Thermal) whose frontend hook switches on msg.type before
// applying msg.data, rather than consuming a flat frame directly.
type StateEnvelope struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

// Event type strings used in StateEnvelope.Type. These mirror the EVT.*
// constants referenced by the frontend hooks; if the frontend's
// constants.js uses different literal values, update these to match.
const (
	EvtState         = "STATE"
	EvtData          = "DATA"
	EvtPointRecorded = "POINT_RECORDED"
	EvtSweepComplete = "SWEEP_COMPLETE"
	EvtPhaseChange   = "PHASE_CHANGE"
)

// Shared phase values for lab state machines (mirrors frontend
// constants.js PHASE, and simulator.PhaseIdle/PhaseManual/PhaseSweeping
// already defined in hydraulic_pressure.go).