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
//	CMD_SET_MAGNETIC_FIELD | CMD_SET_FIELD  {fieldOe, angleDeg?}
//	CMD_SET_ANGLE                           {angleDeg, fieldOe?}
//	CMD_SET_TEMPERATURE                     {targetTK}
//	CMD_START_SWEEP                         {fromK, toK, rateKmin, fieldOe?, angleDeg?}
//	                                        -> one MEASUREMENT per point of the 100-point
//	                                           dataset grid (87.0 .. 136.8 K) inside the window,
//	                                           emitted when the ramp passes that temperature.
//	CMD_STOP
//	CMD_MEASURE                             -> one MEASUREMENT event at the current T
//	CMD_LOAD_CURVE                          {fieldOe?, angleDeg? | anglesDeg?, fromK?, toK?, stepK?}
//	                                        -> a whole rho(T) curve per angle as MEASUREMENT
//	                                           events (source "curve"), instantly. Without stepK
//	                                           the 100-point dataset grid is used. The live
//	                                           conditions of the simulator are NOT changed.
//
// Field / angle rule. The orientation alpha of the field only changes rho(T)
// when a field is applied: at H = 0 every alpha is curve 1 of the dataset. So
//
//	- selecting an angle while H = 0 applies H = 15 kOe (the dataset field),
//	- setting H = 0 resets alpha to 0 (no field, no orientation),
//	- alpha > 0 never coexists with H = 0 (a request that asks for it gets
//	  H = 15 kOe), so every sweep / measurement / curve at alpha > 0 reads the
//	  (H = 15 kOe, alpha) column of fieldRawRows.
//
// The resulting H and alpha are echoed in the telemetry frame.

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

	// The default sweep window is exactly the 100-point dataset grid
	// (fieldRawRows: 87.0 .. 136.8 K), cooling from the top.
	fieldDefaultSweepFromK = 136.8
	fieldDefaultSweepToK   = 87.0

	// Virtual-lab time is accelerated: 150 K/min registers the 100 points of the
	// default window in about 20 s (~5 points/s), the maximum (600 K/min) in 5 s.
	fieldDefaultSweepRate = 150.0 // K/min
	fieldMinSweepRate     = 0.5
	fieldMaxSweepRate     = 600.0 // K/min

	// Step of the fallback grid, used only when a sweep window holds fewer than
	// two points of the dataset grid. Normal sweeps and curve loads sample the
	// dataset grid itself (see fieldRhoTable.gridBetween).
	fieldSampleStepK = 0.5

	// rho below this counts as the superconducting state (uOhm*cm).
	fieldScThresholdUOhmCm = 1e-4

	// half-width of the central difference used for d(rho)/dT.
	fieldDerivHalfWindowK = 0.5

	// CMD_LOAD_CURVE limits: a request can emit at most
	// fieldLoadMaxAngles * (range / fieldLoadMinStepK) events.
	fieldLoadMaxAngles = 16
	fieldLoadMinStepK  = 0.25
	fieldLoadMaxStepK  = 5.0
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

	// Upper saddle point (shoulder at the top of the transition) of the rho(T)
	// curve of the CURRENT (H, alpha), on the dataset grid. Information only:
	// the UI finds the saddle of every recorded run with the same algorithm
	// (findUpperSaddlePoint in curveAnalysis.js).
	HasUpperSaddle   bool    `json:"hasUpperSaddle"`
	UpperSaddleTempK float64 `json:"upperSaddleTempK"`
	UpperSaddleRho   float64 `json:"upperSaddleRho"`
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
	DRhoDT            float64 `json:"dRhoDT"` // uOhm*cm/K, same central difference as the frame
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

	// CMD_LOAD_CURVE only.
	AnglesDeg []float64 `json:"anglesDeg"`
	StepK     *float64  `json:"stepK"`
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
	tcPeakK       float64
	saddle        fieldSaddle
	hasSaddle     bool

	// sweepGrid lists the temperatures registered during the running sweep, in
	// sweep order; sweepNext is the index of the next one to emit.
	sweepGrid []float64
	sweepNext int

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

// fieldEffectiveField is the field that actually belongs to a requested
// (H, alpha): a tilted field (alpha > 0) needs a field. At H = 0 the dataset has
// one curve only, so an angle without a field is answered with the dataset field.
func fieldEffectiveField(fieldOe, angleDeg float64) float64 {
	if fieldOe <= 0 && angleDeg > 0 {
		return fieldRefOe
	}
	return fieldOe
}

// applyConditions stores the requested field / angle and enforces the rule
// described at the top of the file.
func (sim *FieldSimulator) applyConditions(cmd fieldCommand) {
	fieldGiven, angleGiven := cmd.FieldOe != nil, cmd.AngleDeg != nil
	if fieldGiven {
		sim.fieldOe = fieldClamp(*cmd.FieldOe, fieldMinOe, fieldMaxOe)
	}
	if angleGiven {
		sim.angleDeg = fieldClamp(*cmd.AngleDeg, fieldAngleMinDeg, fieldAngleMaxDeg)
	}
	switch {
	case fieldGiven && !angleGiven && sim.fieldOe == 0:
		sim.angleDeg = 0 // zero field: no orientation
	case angleGiven && !fieldGiven && sim.fieldOe == 0:
		sim.fieldOe = fieldRefOe // an angle was selected: apply the dataset field
	}
	sim.fieldOe = fieldEffectiveField(sim.fieldOe, sim.angleDeg)
	sim.refreshTransition()
}

func (sim *FieldSimulator) refreshTransition() {
	sim.tcPeakK = sim.table.transitionK(sim.fieldOe, sim.angleDeg)
	sim.saddle, sim.hasSaddle = sim.table.upperSaddle(sim.fieldOe, sim.angleDeg)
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
			sim.sweepRateKmin = fieldClamp(*cmd.RateKmin, fieldMinSweepRate, fieldMaxSweepRate)
		}
		sim.temperatureK = sim.sweepFromK
		sim.targetTempK = sim.sweepToK
		sim.timeS = 0
		sim.sweepGrid = sim.table.gridBetween(sim.sweepFromK, sim.sweepToK)
		if len(sim.sweepGrid) < 2 {
			sim.sweepGrid = fieldTempGrid(sim.sweepFromK, sim.sweepToK, fieldSampleStepK)
		}
		sim.sweepNext = 0
		sim.phase = fieldPhaseSweeping
		sim.emitDueSweepPoints() // a grid point at the start temperature is taken at once

	case "STOP":
		sim.phase = fieldPhaseIdle
		sim.targetTempK = sim.temperatureK

	case "MEASURE":
		sim.emitMeasurementAt(sim.temperatureK, "manual")

	case "LOAD_CURVE":
		if sweeping {
			sim.emitError(FieldErrBusySweeping, name, "curves cannot be loaded during a sweep; send STOP first")
			return
		}
		sim.loadCurves(name, cmd)

	default:
		sim.emitError(FieldErrUnknownCommand, name, "unknown command "+strconv.Quote(msgType))
	}
}

func (sim *FieldSimulator) emitError(code, cmd, message string) {
	sim.events = append(sim.events, FieldError{Type: "ERROR", Code: code, Message: message, Cmd: cmd})
}

func (sim *FieldSimulator) emitMeasurementAt(tempK float64, source string) {
	sim.emitMeasurementFor(tempK, sim.fieldOe, sim.angleDeg, source)
}

// emitMeasurementFor reads rho for explicit conditions, so a curve can be
// produced for any (H, alpha) without touching the live simulator state.
func (sim *FieldSimulator) emitMeasurementFor(tempK, fieldOe, angleDeg float64, source string) {
	rho := sim.table.rho(tempK, fieldOe, angleDeg)
	h := fieldDerivHalfWindowK
	dRho := (sim.table.rho(tempK+h, fieldOe, angleDeg) - sim.table.rho(tempK-h, fieldOe, angleDeg)) / (2 * h)
	sim.seq++
	sim.events = append(sim.events, FieldMeasurement{
		Type:              "MEASUREMENT",
		Source:            source,
		Seq:               sim.seq,
		TimeS:             sim.timeS,
		TemperatureK:      tempK,
		FieldOe:           fieldOe,
		AngleDeg:          angleDeg,
		ResistivityuOhmCm: rho,
		DRhoDT:            dRho,
		IsSuperconducting: rho < fieldScThresholdUOhmCm,
	})
}

// emitDueSweepPoints emits every grid point the ramp has reached or passed
// since the last call, in sweep order. A fast ramp may pass several points
// within one frame; all of them are emitted, none is skipped.
func (sim *FieldSimulator) emitDueSweepPoints() {
	dir := 1.0
	if sim.sweepToK < sim.sweepFromK {
		dir = -1.0
	}
	for sim.sweepNext < len(sim.sweepGrid) {
		g := sim.sweepGrid[sim.sweepNext]
		if dir*(sim.temperatureK-g) < -1e-9 {
			return
		}
		sim.emitMeasurementAt(g, "sweep")
		sim.sweepNext++
	}
}

// loadCurves emits one complete rho(T) curve per requested angle. Missing
// parameters fall back to the live conditions and to the sweep window.
func (sim *FieldSimulator) loadCurves(name string, cmd fieldCommand) {
	field := sim.fieldOe
	if cmd.FieldOe != nil {
		field = fieldClamp(*cmd.FieldOe, fieldMinOe, fieldMaxOe)
	}

	angles := []float64{sim.angleDeg}
	switch {
	case len(cmd.AnglesDeg) > fieldLoadMaxAngles:
		sim.emitError(FieldErrInvalidParam, name, "anglesDeg holds at most "+strconv.Itoa(fieldLoadMaxAngles)+" values")
		return
	case len(cmd.AnglesDeg) > 0:
		angles = make([]float64, len(cmd.AnglesDeg))
		for i, a := range cmd.AnglesDeg {
			angles[i] = fieldClamp(a, fieldAngleMinDeg, fieldAngleMaxDeg)
		}
	case cmd.AngleDeg != nil:
		angles = []float64{fieldClamp(*cmd.AngleDeg, fieldAngleMinDeg, fieldAngleMaxDeg)}
	}

	from, to := sim.sweepFromK, sim.sweepToK
	if cmd.FromK != nil {
		from = fieldClamp(*cmd.FromK, fieldTempMinK, fieldTempMaxK)
	}
	if cmd.ToK != nil {
		to = fieldClamp(*cmd.ToK, fieldTempMinK, fieldTempMaxK)
	}
	// Default: the 100-point dataset grid. An explicit stepK asks for a
	// uniform grid instead.
	var grid []float64
	if cmd.StepK != nil {
		grid = fieldTempGrid(from, to, fieldClamp(*cmd.StepK, fieldLoadMinStepK, fieldLoadMaxStepK))
	} else if grid = sim.table.gridBetween(from, to); len(grid) < 2 {
		grid = fieldTempGrid(from, to, fieldSampleStepK)
	}
	for _, a := range angles {
		h := fieldEffectiveField(field, a) // an angle curve needs a field
		for _, t := range grid {
			sim.emitMeasurementFor(t, h, a, "curve")
		}
	}
}

// fieldTempGrid lists from, from±step, ... and always ends exactly on "to".
func fieldTempGrid(from, to, step float64) []float64 {
	dir := 1.0
	if to < from {
		dir = -1.0
	}
	n := int(math.Floor(math.Abs(to-from)/step + 1e-9))
	out := make([]float64, 0, n+2)
	for i := 0; i <= n; i++ {
		out = append(out, from+dir*float64(i)*step)
	}
	if math.Abs(out[len(out)-1]-to) > 1e-6 {
		out = append(out, to)
	}
	return out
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

		sim.emitDueSweepPoints()

		if reached {
			sim.phase = fieldPhaseIdle
			sim.targetTempK = sim.temperatureK
			sim.sweepGrid = nil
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
		HasUpperSaddle:          sim.hasSaddle,
		UpperSaddleTempK:        sim.saddle.TempK,
		UpperSaddleRho:          sim.saddle.Rho,
	}, true
}
