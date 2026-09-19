package simulator

import (
	"bytes"
	"encoding/json"
	"strings"
)

type LabSimulator interface {
	HandleMessage(msgType string, raw json.RawMessage)
	Tick(dt float64) (any, bool)
}

const (
	PhaseIdle          = "IDLE"
	PhaseManual        = "MANUAL"
	PhaseSweeping      = "SWEEPING"
	PhaseMeasuring     = "MEASURING"
	PhaseQuenchWarning = "QUENCH_WARNING"
)

const (
	EvtState         = "STATE"
	EvtData          = "DATA"
	EvtPointRecorded = "POINT_RECORDED"
	EvtSweepComplete = "SWEEP_COMPLETE"
	EvtPhaseChange   = "PHASE_CHANGE"
	EvtError         = "ERROR"
)

type StateEnvelope struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func NormalizeCmdType(msgType string) string {
	s := strings.TrimSpace(msgType)
	s = strings.ToUpper(s)
	s = strings.NewReplacer("-", "_", " ", "_", ":", "_", ".", "_").Replace(s)

	for strings.Contains(s, "__") {
		s = strings.ReplaceAll(s, "__", "_")
	}
	s = strings.Trim(s, "_")

	for _, prefix := range []string{"CMD_", "COMMAND_", "ACTION_", "EVT_", "EVENT_"} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimPrefix(s, prefix)
			break
		}
	}
	return s
}

func ExtractPayload(raw json.RawMessage) json.RawMessage {
	var env struct {
		Payload json.RawMessage `json:"payload"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err == nil {
		if isPopulatedObject(env.Payload) {
			return env.Payload
		}
		if isPopulatedObject(env.Data) {
			return env.Data
		}
	}
	return raw
}

func isPopulatedObject(v json.RawMessage) bool {
	t := bytes.TrimSpace(v)
	if len(t) == 0 {
		return false
	}
	if bytes.Equal(t, []byte("null")) || bytes.Equal(t, []byte("{}")) {
		return false
	}
	return true
}
