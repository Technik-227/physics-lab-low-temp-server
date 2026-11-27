package simulator

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// Lab No 4 - effect of a magnetic field on the superconducting transition of
// YBa2Cu3O7-d. WebSocket route: /ws/field.
//
// Server -> client messages
//
//	telemetry frame (60 Hz)  FieldFrame        has a "phase" string
//	measurement event        FieldMeasurement  has "type":"MEASUREMENT"
//	error event              FieldError        has "type":"ERROR" (a command was rejected)
//
// Client -> server commands (a leading "CMD_" is optional, case-insensitive;
// parameters are read from the top level or from a nested "payload" object)
//
//	CMD_SET_MAGNETIC_FIELD | CMD_SET_FIELD  {fieldOe}
//	CMD_SET_ANGLE                           {angleDeg}
//	CMD_SET_TEMPERATURE                     {targetTK}
//	CMD_START_SWEEP                         {fromK, toK, rateKmin, fieldOe?, angleDeg?}
//	CMD_STOP
//	CMD_MEASURE                             -> one MEASUREMENT event at the current T

const (
	fieldPhaseIdle     = "IDLE"
	fieldPhaseManual   = "MANUAL"
	fieldPhaseSweeping = "SWEEPING"
)

const (
	fieldMinOe = 0.0
	// The CSV holds H = 0 and H = 15 kOe only, so 15 kOe is the largest field
	// the server can answer with real data.
	fieldRefOe = 15000.0
	fieldMaxOe = fieldRefOe

	fieldAngleMinDeg = 0.0
	fieldAngleMaxDeg = 90.0

	fieldTempMinK     = 80.0
	fieldTempMaxK     = 140.0
	fieldDefaultTempK = 130.0

	fieldDefaultSweepFromK = 130.0
	fieldDefaultSweepToK   = 80.0
	fieldDefaultSweepRate  = 2.0 // K/min
	fieldMinSweepRate      = 0.1

	// During a sweep one MEASUREMENT is emitted per step, at exact multiples
	// of the step counted from the sweep start (130.0, 129.5, 129.0, ...).
	fieldSampleStepK = 0.5

	// rho below this counts as the superconducting state (uOhm*cm).
	fieldScThresholdUOhmCm = 1e-4

	// half-width of the central difference used for d(rho)/dT.
	fieldDerivHalfWindowK = 0.5
)

// FieldFrame is the 60 Hz telemetry frame.
type FieldFrame struct {
	Phase                   string  `json:"phase"`
	TimeS                   float64 `json:"timeS"`
	TemperatureK            float64 `json:"temperatureK"`
	TargetTemperatureK      float64 `json:"targetTemperatureK"`
	FieldOe                 float64 `json:"fieldOe"`
	AngleDeg                float64 `json:"angleDeg"`
	SampleResistivityuOhmCm float64 `json:"sampleResistivityuOhmCm"`
	DRhoDT                  float64 `json:"dRhoDT"`
	CriticalTempDerivativeK float64 `json:"criticalTempDerivativeK"`
	IsSuperconducting       bool    `json:"isSuperconducting"`
}

// FieldMeasurement is one (T, rho) reading taken from the embedded dataset.
// It deliberately has no "phase" key, so clients can tell it from a frame.
type FieldMeasurement struct {
	Type              string  `json:"type"`   // always "MEASUREMENT"
	Source            string  `json:"source"` // "manual" | "sweep"
	Seq               int     `json:"seq"`    // 1, 2, 3 ... per connection
	TimeS             float64 `json:"timeS"`
	TemperatureK      float64 `json:"temperatureK"`
	FieldOe           float64 `json:"fieldOe"`
	AngleDeg          float64 `json:"angleDeg"`
	ResistivityuOhmCm float64 `json:"resistivityuOhmCm"`
	IsSuperconducting bool    `json:"isSuperconducting"`
}

// Machine-readable codes carried by FieldError / the "ERROR" event.
const (
	FieldErrUnknownCommand = "UNKNOWN_COMMAND"
	FieldErrBusySweeping   = "BUSY_SWEEPING"
	FieldErrMissingParam   = "MISSING_PARAM"
	FieldErrInvalidParam   = "INVALID_PARAM"
)

// FieldError tells the client that a command was ignored, instead of dropping
// it silently. It has no "phase" key, so older clients that only look for
// "phase" / "MEASUREMENT" simply ignore it.
type FieldError struct {
	Type    string `json:"type"` // always "ERROR"
	Code    string `json:"code"`
	Message string `json:"message"`
	Cmd     string `json:"cmd,omitempty"` // normalised command name, e.g. "SET_FIELD"
}

type fieldCommand struct {
	FieldOe  *float64 `json:"fieldOe"`
	AngleDeg *float64 `json:"angleDeg"`
	TargetTK *float64 `json:"targetTK"`
	FromK    *float64 `json:"fromK"`
	ToK      *float64 `json:"toK"`
	RateKmin *float64 `json:"rateKmin"`
}

type FieldSimulator struct {
	table *fieldRhoTable

	phase         string
	timeS         float64
	fieldOe       float64
	angleDeg      float64
	temperatureK  float64
	targetTempK   float64
	sweepFromK    float64
	sweepToK      float64
	sweepRateKmin float64
	lastLoggedK   float64
	tcPeakK       float64

	seq    int
	events []any
}

func NewFieldSimulator() LabSimulator {
	sim := &FieldSimulator{
		table:         fieldTable,
		phase:         fieldPhaseIdle,
		temperatureK:  fieldDefaultTempK,
		targetTempK:   fieldDefaultTempK,
		sweepFromK:    fieldDefaultSweepFromK,
		sweepToK:      fieldDefaultSweepToK,
		sweepRateKmin: fieldDefaultSweepRate,
	}
	sim.refreshTransition()
	return sim
}

func fieldNormalizeCmd(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "CMD_")
	if s == "SET_MAGNETIC_FIELD" {
		return "SET_FIELD"
	}
	return s
}

// parseFieldCommand reads the parameters from the top level and from an
// optional nested "payload" object (keys present in payload win). The first
// decoding problem - typically a number sent as a string - is returned so the
// caller can report it; Go's decoder still fills every field it could read.
func parseFieldCommand(raw json.RawMessage) (fieldCommand, error) {
	var cmd fieldCommand
	firstErr := json.Unmarshal(raw, &cmd)
	var wrap struct {
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(raw, &wrap) == nil && len(wrap.Payload) > 0 && string(wrap.Payload) != "null" {
		if err := json.Unmarshal(wrap.Payload, &cmd); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return cmd, firstErr
}

func (sim *FieldSimulator) applyConditions(cmd fieldCommand) {
	if cmd.FieldOe != nil {
		sim.fieldOe = fieldClamp(*cmd.FieldOe, fieldMinOe, fieldMaxOe)
	}
	if cmd.AngleDeg != nil {
		sim.angleDeg = fieldClamp(*cmd.AngleDeg, fieldAngleMinDeg, fieldAngleMaxDeg)
	}
	sim.refreshTransition()
}

func (sim *FieldSimulator) refreshTransition() {
	sim.tcPeakK = sim.table.transitionK(sim.fieldOe, sim.angleDeg)
}

func (sim *FieldSimulator) HandleMessage(msgType string, raw json.RawMessage) {
	name := fieldNormalizeCmd(msgType)
	cmd, err := parseFieldCommand(raw)
	if err != nil {
		sim.emitError(FieldErrInvalidParam, name, "malformed parameter (numbers must be JSON numbers): "+err.Error())
		return
	}
	sweeping := sim.phase == fieldPhaseSweeping

	switch name {
	case "SET_FIELD", "SET_ANGLE":
		if sweeping { // conditions are frozen during a sweep; STOP first
			sim.emitError(FieldErrBusySweeping, name, "conditions are frozen during a sweep; send STOP first")
			return
		}
		if cmd.FieldOe == nil && cmd.AngleDeg == nil {
			sim.emitError(FieldErrMissingParam, name, "expected fieldOe or angleDeg")
			return
		}
		sim.phase = fieldPhaseManual
		sim.applyConditions(cmd)

	case "SET_TEMPERATURE":
		if sweeping {
			sim.emitError(FieldErrBusySweeping, name, "temperature is controlled by the sweep; send STOP first")
			return
		}
		if cmd.TargetTK == nil {
			sim.emitError(FieldErrMissingParam, name, "expected targetTK")
			return
		}
		sim.phase = fieldPhaseManual
		sim.targetTempK = fieldClamp(*cmd.TargetTK, fieldTempMinK, fieldTempMaxK)
		sim.temperatureK = sim.targetTempK

	case "START_SWEEP":
		sim.applyConditions(cmd)
		if cmd.FromK != nil {
			sim.sweepFromK = fieldClamp(*cmd.FromK, fieldTempMinK, fieldTempMaxK)
		}
		if cmd.ToK != nil {
			sim.sweepToK = fieldClamp(*cmd.ToK, fieldTempMinK, fieldTempMaxK)
		}
		if cmd.RateKmin != nil {
			sim.sweepRateKmin = math.Max(fieldMinSweepRate, *cmd.RateKmin)
		}
		sim.temperatureK = sim.sweepFromK
		sim.targetTempK = sim.sweepToK
		sim.lastLoggedK = sim.sweepFromK
		sim.timeS = 0
		sim.phase = fieldPhaseSweeping
		sim.emitMeasurementAt(sim.sweepFromK, "sweep")

	case "STOP":
		sim.phase = fieldPhaseIdle
		sim.targetTempK = sim.temperatureK

	case "MEASURE":
		sim.emitMeasurementAt(sim.temperatureK, "manual")

	default:
		sim.emitError(FieldErrUnknownCommand, name, "unknown command "+strconv.Quote(msgType))
	}
}

func (sim *FieldSimulator) emitError(code, cmd, message string) {
	sim.events = append(sim.events, FieldError{Type: "ERROR", Code: code, Message: message, Cmd: cmd})
}

func (sim *FieldSimulator) emitMeasurementAt(tempK float64, source string) {
	rho := sim.table.rho(tempK, sim.fieldOe, sim.angleDeg)
	sim.seq++
	sim.events = append(sim.events, FieldMeasurement{
		Type:              "MEASUREMENT",
		Source:            source,
		Seq:               sim.seq,
		TimeS:             sim.timeS,
		TemperatureK:      tempK,
		FieldOe:           sim.fieldOe,
		AngleDeg:          sim.angleDeg,
		ResistivityuOhmCm: rho,
		IsSuperconducting: rho < fieldScThresholdUOhmCm,
	})
}

// DrainEvents is picked up by main.go's eventDrainer hook.
func (sim *FieldSimulator) DrainEvents() []any {
	ev := sim.events
	sim.events = nil
	return ev
}

func (sim *FieldSimulator) Tick(dt float64) (any, bool) {
	sim.timeS += dt

	if sim.phase == fieldPhaseSweeping {
		dir := 1.0
		if sim.sweepToK < sim.sweepFromK {
			dir = -1.0
		}
		sim.temperatureK += dir * (sim.sweepRateKmin / 60.0) * dt
		reached := dir*(sim.temperatureK-sim.sweepToK) >= 0
		if reached {
			sim.temperatureK = sim.sweepToK
		}

		for dir*(sim.temperatureK-(sim.lastLoggedK+dir*fieldSampleStepK)) >= -1e-9 {
			sim.lastLoggedK += dir * fieldSampleStepK
			if dir*(sim.lastLoggedK-sim.sweepToK) > 1e-9 {
				break
			}
			sim.emitMeasurementAt(sim.lastLoggedK, "sweep")
		}

		if reached {
			if math.Abs(sim.lastLoggedK-sim.sweepToK) > 1e-6 {
				sim.emitMeasurementAt(sim.sweepToK, "sweep")
				sim.lastLoggedK = sim.sweepToK
			}
			sim.phase = fieldPhaseIdle
			sim.targetTempK = sim.temperatureK
		}
	}

	t := sim.temperatureK
	rho := sim.table.rho(t, sim.fieldOe, sim.angleDeg)
	h := fieldDerivHalfWindowK
	dRho := (sim.table.rho(t+h, sim.fieldOe, sim.angleDeg) -
		sim.table.rho(t-h, sim.fieldOe, sim.angleDeg)) / (2 * h)

	return FieldFrame{
		Phase:                   sim.phase,
		TimeS:                   sim.timeS,
		TemperatureK:            t,
		TargetTemperatureK:      sim.targetTempK,
		FieldOe:                 sim.fieldOe,
		AngleDeg:                sim.angleDeg,
		SampleResistivityuOhmCm: rho,
		DRhoDT:                  dRho,
		CriticalTempDerivativeK: sim.tcPeakK,
		IsSuperconducting:       rho < fieldScThresholdUOhmCm,
	}, true
}
