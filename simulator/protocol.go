package simulator

import (
	"bytes"
	"encoding/json"
	"strings"
)

type LabSimulator interface {
	HandleMessage(msgType string, raw json.RawMessage)
	Tick(dt float64) (frame any, send bool)
}

type commandEnvelope struct {
	Data    json.RawMessage `json:"data"`
	Payload json.RawMessage `json:"payload"`
}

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

func NormalizeCmdType(msgType string) string {
	upper := strings.ToUpper(strings.TrimSpace(msgType))
	return strings.TrimPrefix(upper, "CMD_")
}

type StateEnvelope struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

const (
	EvtState         = "STATE"
	EvtData          = "DATA"
	EvtPointRecorded = "POINT_RECORDED"
	EvtSweepComplete = "SWEEP_COMPLETE"
	EvtPhaseChange   = "PHASE_CHANGE"
)
