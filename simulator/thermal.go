package simulator

import (
	"encoding/json"
	"math"
	"math/rand"
	"time"
)

const (
	thermalCmdSetBaseTemp        = "SET_BASE_TEMP"
	thermalCmdSetGradientHeater  = "SET_GRADIENT_HEATER"
	thermalCmdSetBreakawayHeater = "SET_BREAKAWAY_HEATER"
	thermalCmdSetSolenoidCurrent = "SET_SOLENOID_CURRENT"
	thermalCmdStartSweep         = "START_SWEEP"
	thermalCmdStop               = "STOP"
	thermalCmdReset              = "RESET"
	thermalCmdSyncState          = "SYNC_STATE"
	thermalCmdRecordPoint        = "RECORD_POINT"
)

const (
	thermalMinK = 1.6
	thermalMaxK = 320.0

	thermalTauS = 3.5

	gradientKPerMW  = 0.06
	breakawayKPerMW = 0.11
	solenoidKPerA2  = 0.004

	thermalNoiseFraction = 0.003

	defaultSweepFromK  = 2.0
	defaultSweepToK    = 10.0
	defaultSweepStepK  = 0.5
	defaultSweepDwellS = 2.5

	maxGradientPowerMW  = 20.0
	maxBreakawayPowerMW = 45.0
	maxSolenoidCurrentA = 1.0

	tcK              = 7.2
	hc0Oe            = 306.0
	solenoidOePerAmp = 650.0

	rodDiameterM = 0.00435
	tapGapM      = 0.05

	thermometerBaseCurrentUA  = 10.0
	heaterCoilResistanceOhm   = 100.0
	thermocoupleSeebeckUVPerK = 42.0

	telemetryTickDivisor = 3

	sweepEpsK = 1e-9
)

var sampleAreaM2 = math.Pi * math.Pow(rodDiameterM/2, 2)

func criticalFieldOeFor(tK float64) float64 {
	if tK >= tcK {
		return 0
	}
	ratio := tK / tcK
	v := hc0Oe * (1 - ratio*ratio)
	if v < 0 {
		return 0
	}
	return v
}

func isSuperconductingFor(fieldOe, tK float64) bool {
	return tK < tcK && fieldOe < criticalFieldOeFor(tK)
}

func normalLambdaFor(tK float64) float64 {
	const a = 55.0
	const b = 0.011
	const c = 6.0
	return (a*tK)/(1+b*tK*tK*tK) + c
}

func supercondLambdaFor(tK float64) float64 {
	if tK <= 0 {
		return 0
	}
	ratio := tK / tcK
	if ratio > 1 {
		ratio = 1
	}
	return normalLambdaFor(tK) * math.Pow(ratio, 2.5)
}

type ThermalFrame struct {
	Phase               string  `json:"phase"`
	TimeS               float64 `json:"timeS"`
	TemperatureK        float64 `json:"temperatureK"`
	BaseTemperatureSetK float64 `json:"baseTemperatureSetK"`
	TargetTemperatureK  float64 `json:"targetTemperatureK"`
	EffectiveTargetK    float64 `json:"effectiveTargetK"`

	FieldOe           float64 `json:"fieldOe"`
	CriticalFieldOe   float64 `json:"criticalFieldOe"`
	IsSuperconducting bool    `json:"isSuperconducting"`

	GradientHeaterOn  bool    `json:"gradientHeaterOn"`
	GradientPowerMW   float64 `json:"gradientPowerMW"`
	BreakawayHeaterOn bool    `json:"breakawayHeaterOn"`
	BreakawayPowerMW  float64 `json:"breakawayPowerMW"`

	SolenoidCurrentA float64 `json:"solenoidCurrentA"`

	DeltaTK        float64 `json:"deltaTK"`
	LambdaWmK      float64 `json:"lambdaWmK"`
	ThermocoupleUV float64 `json:"thermocoupleUV"`

	ThermometerOhm       float64 `json:"thermometerOhm"`
	ThermometerCurrentUA float64 `json:"thermometerCurrentUA"`

	VoltmeterV727mV float64 `json:"voltmeterV727mV"`
	VoltmeterV734mV float64 `json:"voltmeterV734mV"`
	VoltmeterV238uV float64 `json:"voltmeterV238uV"`

	SweepActive   bool    `json:"sweepActive"`
	SweepProgress float64 `json:"sweepProgress"`
	HeaterPercent float64 `json:"heaterPercent"`
	SweepFromK    float64 `json:"sweepFromK"`
	SweepToK      float64 `json:"sweepToK"`
	SweepStepK    float64 `json:"sweepStepK"`
	SweepDwellS   float64 `json:"sweepDwellS"`
	SweepSetpntK  float64 `json:"sweepSetpointK"`
}

// ThermalPoint mirrors exactly what the Zustand dataset rows expect, so
// addRecordedPoint() can push it straight into the results table.
type ThermalPoint struct {
	ID           int     `json:"id"`
	TemperatureK float64 `json:"temperatureK"`
	SetpointK    float64 `json:"setpointK"`
	PowerMW      float64 `json:"powerMW"`
	DeltaTK      float64 `json:"deltaTK"`
	LambdaWmK    float64 `json:"lambdaWmK"`
	FieldOe      float64 `json:"fieldOe"`
	State        string  `json:"state"`
}

// thermalCommand accepts every spelling the client has ever used for a
// field. Pointers matter: a nil pointer means "the client did not send
// this key", which is what lets a partial command (e.g. a heater toggle
// with no power value) update one field without zeroing its neighbours.
type thermalCommand struct {
	// SET_BASE_TEMP
	TemperatureK       *float64 `json:"temperatureK"`
	TargetTemperatureK *float64 `json:"targetTemperatureK"`
	BaseTempK          *float64 `json:"baseTemperatureK"`

	// Generic single-channel shape: {on, powerMW} / {currentA}
	On       *bool    `json:"on"`
	Enabled  *bool    `json:"enabled"`
	PowerMW  *float64 `json:"powerMW"`
	CurrentA *float64 `json:"currentA"`

	// Explicit per-channel shape (used by START_SWEEP / SYNC_STATE)
	GradientHeaterOn      *bool    `json:"gradientHeaterOn"`
	GradientPowerMW       *float64 `json:"gradientPowerMW"`
	GradientHeaterPowerMW *float64 `json:"gradientHeaterPowerMW"`

	BreakawayHeaterOn      *bool    `json:"breakawayHeaterOn"`
	BreakawayPowerMW       *float64 `json:"breakawayPowerMW"`
	BreakawayHeaterPowerMW *float64 `json:"breakawayHeaterPowerMW"`

	SolenoidCurrentA *float64 `json:"solenoidCurrentA"`

	// START_SWEEP
	FromK  *float64 `json:"fromK"`
	StartK *float64 `json:"startK"`
	ToK    *float64 `json:"toK"`
	EndK   *float64 `json:"endK"`
	StepK  *float64 `json:"stepK"`
	DwellS *float64 `json:"dwellS"`
}

func firstFloat(vals ...*float64) *float64 {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func firstBool(vals ...*bool) *bool {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

// ─────────────────────────────────────────────────────────────────────
// Simulator
// ─────────────────────────────────────────────────────────────────────

type ThermalSimulator struct {
	phase     string
	prevPhase string
	timeS     float64

	temperatureK float64

	// baseTemperatureSetK is the operator's manual set point. The sweep
	// drives sweepSetpointK instead, so starting (or stopping) a sweep
	// never destroys what the operator dialled in.
	baseTemperatureSetK float64
	sweepSetpointK      float64

	gradientHeaterOn      bool
	gradientHeaterPowerMW float64

	breakawayHeaterOn      bool
	breakawayHeaterPowerMW float64

	solenoidCurrentA float64

	sweepFromK         float64
	sweepToK           float64
	sweepStepK         float64
	sweepDwellS        float64
	sweepDwellElapsedS float64
	sweepDirection     float64

	nextPointID int
	tickCount   uint64

	// events is the out-of-band queue drained by the connection writer
	// (see DrainEvents). Recorded points and lifecycle notifications go
	// here so they are never swallowed by telemetry throttling.
	events []any

	rng *rand.Rand
}

func NewThermalSimulator() LabSimulator {
	return &ThermalSimulator{
		phase:               PhaseIdle,
		prevPhase:           PhaseIdle,
		temperatureK:        defaultSweepFromK,
		baseTemperatureSetK: defaultSweepFromK,
		sweepSetpointK:      defaultSweepFromK,

		// Matches the store's RESET_TELEMETRY defaults so the first frame
		// a fresh client receives agrees with what its sliders show.
		gradientHeaterPowerMW: 4,

		sweepFromK:     defaultSweepFromK,
		sweepToK:       defaultSweepToK,
		sweepStepK:     defaultSweepStepK,
		sweepDwellS:    defaultSweepDwellS,
		sweepDirection: 1,
		nextPointID:    1,
		rng:            rand.New(rand.NewSource(time.Now().UnixNano())),
	}
}

// DrainEvents hands the connection writer any queued non-telemetry
// messages. main.go type-asserts for this, so simulators that don't
// implement it are unaffected.
func (sim *ThermalSimulator) DrainEvents() []any {
	if len(sim.events) == 0 {
		return nil
	}
	out := sim.events
	sim.events = nil
	return out
}

func (sim *ThermalSimulator) emit(evtType string, data any) {
	sim.events = append(sim.events, StateEnvelope{Type: evtType, Data: data})
}

// activeSetpointK is the cold-finger set point actually in force right
// now: the sweep ramp while sweeping, the manual dial otherwise.
func (sim *ThermalSimulator) activeSetpointK() float64 {
	if sim.phase == PhaseSweeping {
		return sim.sweepSetpointK
	}
	return sim.baseTemperatureSetK
}

// effectiveTargetK folds every live actuator into one target. It is
// deliberately mode-agnostic: heater and solenoid contributions apply
// identically during manual operation and during a sweep, so moving a
// slider mid-sweep is visible on the very next tick.
func (sim *ThermalSimulator) effectiveTargetK() float64 {
	target := sim.activeSetpointK()
	if sim.gradientHeaterOn {
		target += gradientKPerMW * sim.gradientHeaterPowerMW
	}
	if sim.breakawayHeaterOn {
		target += breakawayKPerMW * sim.breakawayHeaterPowerMW
	}
	target += solenoidKPerA2 * sim.solenoidCurrentA * sim.solenoidCurrentA
	return clamp(target, thermalMinK, thermalMaxK)
}

// markManual promotes IDLE to MANUAL on any operator input. A sweep in
// progress is never interrupted by a parameter change.
func (sim *ThermalSimulator) markManual() {
	if sim.phase != PhaseSweeping {
		sim.phase = PhaseManual
	}
}

// applyActuators applies whichever actuator fields are present in cmd
// and leaves the rest untouched. Shared by SET_*, START_SWEEP and
// SYNC_STATE so all three routes agree on clamping and aliasing.
func (sim *ThermalSimulator) applyActuators(cmd thermalCommand) {
	if v := firstBool(cmd.GradientHeaterOn); v != nil {
		sim.gradientHeaterOn = *v
	}
	if v := firstFloat(cmd.GradientPowerMW, cmd.GradientHeaterPowerMW); v != nil {
		sim.gradientHeaterPowerMW = clamp(*v, 0, maxGradientPowerMW)
	}
	if v := firstBool(cmd.BreakawayHeaterOn); v != nil {
		sim.breakawayHeaterOn = *v
	}
	if v := firstFloat(cmd.BreakawayPowerMW, cmd.BreakawayHeaterPowerMW); v != nil {
		sim.breakawayHeaterPowerMW = clamp(*v, 0, maxBreakawayPowerMW)
	}
	if v := firstFloat(cmd.SolenoidCurrentA); v != nil {
		sim.solenoidCurrentA = clamp(*v, 0, maxSolenoidCurrentA)
	}
	if v := firstFloat(cmd.TemperatureK, cmd.TargetTemperatureK, cmd.BaseTempK); v != nil {
		sim.baseTemperatureSetK = clamp(*v, thermalMinK, thermalMaxK)
	}
}

func (sim *ThermalSimulator) HandleMessage(msgType string, raw json.RawMessage) {
	var cmd thermalCommand
	if payload := ExtractPayload(raw); len(payload) > 0 {
		// A malformed payload must not wedge the connection: the command
		// is simply ignored and the tick loop keeps running.
		if err := json.Unmarshal(payload, &cmd); err != nil {
			return
		}
	}

	switch NormalizeCmdType(msgType) {

	case thermalCmdSetBaseTemp:
		v := firstFloat(cmd.TemperatureK, cmd.TargetTemperatureK, cmd.BaseTempK)
		if v == nil {
			return
		}
		sim.baseTemperatureSetK = clamp(*v, thermalMinK, thermalMaxK)
		sim.markManual()

	case thermalCmdSetGradientHeater:
		if on := firstBool(cmd.On, cmd.Enabled, cmd.GradientHeaterOn); on != nil {
			sim.gradientHeaterOn = *on
		}
		if p := firstFloat(cmd.PowerMW, cmd.GradientPowerMW, cmd.GradientHeaterPowerMW); p != nil {
			sim.gradientHeaterPowerMW = clamp(*p, 0, maxGradientPowerMW)
		}
		sim.markManual()

	case thermalCmdSetBreakawayHeater:
		if on := firstBool(cmd.On, cmd.Enabled, cmd.BreakawayHeaterOn); on != nil {
			sim.breakawayHeaterOn = *on
		}
		if p := firstFloat(cmd.PowerMW, cmd.BreakawayPowerMW, cmd.BreakawayHeaterPowerMW); p != nil {
			sim.breakawayHeaterPowerMW = clamp(*p, 0, maxBreakawayPowerMW)
		}
		sim.markManual()

	case thermalCmdSetSolenoidCurrent:
		v := firstFloat(cmd.CurrentA, cmd.SolenoidCurrentA)
		if v == nil {
			return
		}
		sim.solenoidCurrentA = clamp(*v, 0, maxSolenoidCurrentA)
		sim.markManual()

	case thermalCmdSyncState:
		// Full-state resync after a reconnect. Everything the client
		// sends wins; anything it omits is preserved.
		sim.applyActuators(cmd)
		sim.markManual()

	case thermalCmdStartSweep:
		sim.startSweep(cmd)

	case thermalCmdStop:
		sim.stopSweep()

	case thermalCmdRecordPoint:
		sim.queuePointAtCurrentState()

	case thermalCmdReset:
		sim.resetAll()
	}
}

// startSweep takes the full run configuration from the payload. Actuator
// settings are applied first so the sweep runs *with* the operator's
// heater and field configuration rather than discarding it, and any
// sweep field the client omits falls back to the current value rather
// than to a hard-coded default.
func (sim *ThermalSimulator) startSweep(cmd thermalCommand) {
	sim.applyActuators(cmd)

	if v := firstFloat(cmd.FromK, cmd.StartK); v != nil {
		sim.sweepFromK = clamp(*v, thermalMinK, thermalMaxK)
	}
	if v := firstFloat(cmd.ToK, cmd.EndK); v != nil {
		sim.sweepToK = clamp(*v, thermalMinK, thermalMaxK)
	}
	if v := firstFloat(cmd.StepK); v != nil && *v > 0 {
		sim.sweepStepK = math.Abs(*v)
	}
	if sim.sweepStepK <= 0 {
		sim.sweepStepK = defaultSweepStepK
	}
	if v := firstFloat(cmd.DwellS); v != nil && *v > 0 {
		sim.sweepDwellS = *v
	}
	if sim.sweepDwellS <= 0 {
		sim.sweepDwellS = defaultSweepDwellS
	}

	sim.sweepDirection = 1
	if sim.sweepToK < sim.sweepFromK {
		sim.sweepDirection = -1
	}

	sim.sweepSetpointK = sim.sweepFromK
	sim.sweepDwellElapsedS = 0
	sim.timeS = 0
	sim.phase = PhaseSweeping
}

func (sim *ThermalSimulator) stopSweep() {
	if sim.phase == PhaseSweeping {
		// Hold wherever the ramp got to, so stopping is a pause rather
		// than an unannounced jump back to the old manual set point.
		sim.baseTemperatureSetK = clamp(sim.sweepSetpointK, thermalMinK, thermalMaxK)
	}
	sim.sweepDwellElapsedS = 0
	sim.phase = PhaseManual
}

func (sim *ThermalSimulator) resetAll() {
	sim.phase = PhaseIdle
	sim.timeS = 0
	sim.temperatureK = defaultSweepFromK
	sim.baseTemperatureSetK = defaultSweepFromK
	sim.sweepSetpointK = defaultSweepFromK
	sim.gradientHeaterOn = false
	sim.gradientHeaterPowerMW = 4
	sim.breakawayHeaterOn = false
	sim.breakawayHeaterPowerMW = 0
	sim.solenoidCurrentA = 0
	sim.sweepFromK = defaultSweepFromK
	sim.sweepToK = defaultSweepToK
	sim.sweepStepK = defaultSweepStepK
	sim.sweepDwellS = defaultSweepDwellS
	sim.sweepDwellElapsedS = 0
	sim.sweepDirection = 1
	sim.nextPointID = 1
}

// ─────────────────────────────────────────────────────────────────────
// Tick
// ─────────────────────────────────────────────────────────────────────

func (sim *ThermalSimulator) Tick(dt float64) (any, bool) {
	sim.tickCount++
	sim.timeS += dt

	recordPending := false
	sweepFinished := false

	// 1. Sweep scheduler. Dwell at each set point, record a data point at
	//    the end of the dwell, then step. The step is evaluated against
	//    the end point *before* it is committed, so the ramp always lands
	//    exactly on sweepToK and never overshoots it.
	if sim.phase == PhaseSweeping {
		sim.sweepDwellElapsedS += dt
		if sim.sweepDwellElapsedS >= sim.sweepDwellS {
			sim.sweepDwellElapsedS = 0
			recordPending = true

			next := sim.sweepSetpointK + sim.sweepDirection*sim.sweepStepK
			past := (sim.sweepDirection > 0 && next > sim.sweepToK+sweepEpsK) ||
				(sim.sweepDirection < 0 && next < sim.sweepToK-sweepEpsK)

			if past {
				sweepFinished = true
			} else {
				sim.sweepSetpointK = clamp(next, thermalMinK, thermalMaxK)
			}
		}
	}

	// 2. Thermal relaxation toward the combined actuator target. Exact
	//    exponential step, so behaviour is stable regardless of dt.
	targetK := sim.effectiveTargetK()
	alpha := 1 - math.Exp(-dt/thermalTauS)
	sim.temperatureK += (targetK - sim.temperatureK) * alpha
	sim.temperatureK = clamp(sim.temperatureK, thermalMinK, thermalMaxK)

	// 3. Instrument model.
	m := sim.measure()

	// 4. A point recorded at the end of a dwell reflects the state that
	//    was just measured, not the next set point.
	if recordPending {
		sim.queuePoint(m)
	}

	if sweepFinished {
		sim.baseTemperatureSetK = clamp(sim.sweepToK, thermalMinK, thermalMaxK)
		sim.phase = PhaseManual
		sim.sweepDwellElapsedS = 0
		sim.emit(EvtSweepComplete, map[string]any{
			"fromK":  sim.sweepFromK,
			"toK":    sim.sweepToK,
			"stepK":  sim.sweepStepK,
			"dwellS": sim.sweepDwellS,
			"points": sim.nextPointID - 1,
		})
	}

	frame := sim.buildFrame(m)

	phaseChanged := sim.phase != sim.prevPhase
	if phaseChanged {
		sim.emit(EvtPhaseChange, map[string]any{"phase": sim.phase, "previous": sim.prevPhase})
		sim.prevPhase = sim.phase
	}

	// 5. Telemetry throttling: 20 Hz steady state, but never delay a
	//    frame that carries a phase transition or accompanies a point.
	send := phaseChanged || recordPending || sweepFinished ||
		sim.tickCount%telemetryTickDivisor == 0

	return StateEnvelope{Type: EvtState, Data: frame}, send
}

type thermalMeasurement struct {
	readingK       float64
	fieldOe        float64
	critFieldOe    float64
	sc             bool
	lambda         float64
	deltaT         float64
	thermocoupleUV float64
	thermometerOhm float64
	thermometerUA  float64
	v727mV         float64
	v734mV         float64
	v238uV         float64
	heaterPercent  float64
}

func (sim *ThermalSimulator) measure() thermalMeasurement {
	noise := 1 + (sim.rng.Float64()*2-1)*thermalNoiseFraction
	reading := math.Max(thermalMinK*0.5, sim.temperatureK*noise)

	fieldOe := sim.solenoidCurrentA * solenoidOePerAmp
	critFieldOe := criticalFieldOeFor(sim.temperatureK)
	scState := isSuperconductingFor(fieldOe, sim.temperatureK)

	lambda := normalLambdaFor(sim.temperatureK)
	if scState {
		lambda = supercondLambdaFor(sim.temperatureK)
	}

	heaterPowerW := sim.gradientHeaterPowerMW / 1000.0
	deltaT := 0.0
	if sim.gradientHeaterOn && lambda > 0 {
		deltaT = (heaterPowerW * tapGapM) / (lambda * sampleAreaM2)
	}

	thermocoupleUV := deltaT * thermocoupleSeebeckUVPerK
	thermometerUA := thermometerBaseCurrentUA
	thermometerOhm := 100 + 2000/reading

	heaterPercent := 0.0
	if sim.gradientHeaterOn {
		heaterPercent += 100 * sim.gradientHeaterPowerMW / maxGradientPowerMW
	}
	if sim.breakawayHeaterOn {
		heaterPercent += 100 * sim.breakawayHeaterPowerMW / maxBreakawayPowerMW
	}

	return thermalMeasurement{
		readingK:       reading,
		fieldOe:        fieldOe,
		critFieldOe:    critFieldOe,
		sc:             scState,
		lambda:         lambda,
		deltaT:         deltaT,
		thermocoupleUV: thermocoupleUV,
		thermometerOhm: thermometerOhm,
		thermometerUA:  thermometerUA,
		v727mV:         math.Sqrt(math.Max(0, heaterPowerW*heaterCoilResistanceOhm)) * 1000.0,
		v734mV:         thermometerOhm * thermometerUA * 1e-3,
		v238uV:         thermocoupleUV,
		heaterPercent:  math.Min(100, heaterPercent),
	}
}

func (sim *ThermalSimulator) queuePointAtCurrentState() {
	sim.queuePoint(sim.measure())
}

func (sim *ThermalSimulator) queuePoint(m thermalMeasurement) {
	if m.lambda <= 0 {
		return
	}
	state := "N"
	if m.sc {
		state = "SC"
	}
	powerMW := 0.0
	if sim.gradientHeaterOn {
		powerMW = sim.gradientHeaterPowerMW
	}
	point := ThermalPoint{
		ID:           sim.nextPointID,
		TemperatureK: m.readingK,
		SetpointK:    sim.activeSetpointK(),
		PowerMW:      powerMW,
		DeltaTK:      m.deltaT,
		LambdaWmK:    m.lambda,
		FieldOe:      m.fieldOe,
		State:        state,
	}
	sim.nextPointID++
	sim.emit(EvtPointRecorded, point)
}

func (sim *ThermalSimulator) buildFrame(m thermalMeasurement) ThermalFrame {
	progress := 0.0
	if span := sim.sweepToK - sim.sweepFromK; math.Abs(span) > sweepEpsK {
		progress = clamp((sim.sweepSetpointK-sim.sweepFromK)/span, 0, 1)
	}

	return ThermalFrame{
		Phase:               sim.phase,
		TimeS:               sim.timeS,
		TemperatureK:        m.readingK,
		BaseTemperatureSetK: sim.baseTemperatureSetK,
		// TargetTemperatureK is what the operator's "target" readout and
		// the cryostat slider bind to: the set point actually in force.
		TargetTemperatureK: sim.activeSetpointK(),
		EffectiveTargetK:   sim.effectiveTargetK(),

		FieldOe:           m.fieldOe,
		CriticalFieldOe:   m.critFieldOe,
		IsSuperconducting: m.sc,

		GradientHeaterOn:  sim.gradientHeaterOn,
		GradientPowerMW:   sim.gradientHeaterPowerMW,
		BreakawayHeaterOn: sim.breakawayHeaterOn,
		BreakawayPowerMW:  sim.breakawayHeaterPowerMW,

		SolenoidCurrentA: sim.solenoidCurrentA,

		DeltaTK:        m.deltaT,
		LambdaWmK:      m.lambda,
		ThermocoupleUV: m.thermocoupleUV,

		ThermometerOhm:       m.thermometerOhm,
		ThermometerCurrentUA: m.thermometerUA,

		VoltmeterV727mV: m.v727mV,
		VoltmeterV734mV: m.v734mV,
		VoltmeterV238uV: m.v238uV,

		SweepActive:   sim.phase == PhaseSweeping,
		SweepProgress: progress,
		HeaterPercent: m.heaterPercent,
		SweepFromK:    sim.sweepFromK,
		SweepToK:      sim.sweepToK,
		SweepStepK:    sim.sweepStepK,
		SweepDwellS:   sim.sweepDwellS,
		SweepSetpntK:  sim.sweepSetpointK,
	}
}
