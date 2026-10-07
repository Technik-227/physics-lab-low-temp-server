package simulator

import (
	"encoding/json"
	"math"
	"math/rand"
	"strconv"
	"strings"
	"time"
)

const (
	thermalCmdSetBaseTemp        = "SET_BASE_TEMP"
	thermalCmdSetGradientHeater  = "SET_GRADIENT_HEATER"
	thermalCmdSetBreakawayHeater = "SET_BREAKAWAY_HEATER"
	thermalCmdSetSolenoidCurrent = "SET_SOLENOID_CURRENT"
	thermalCmdSetSample          = "SET_SAMPLE"
	thermalCmdStartSweep         = "START_SWEEP"
	thermalCmdStop               = "STOP"
	thermalCmdReset              = "RESET"
	thermalCmdSyncState          = "SYNC_STATE"
	thermalCmdRecordPoint        = "RECORD_POINT"
	thermalCmdGetCurve           = "GET_CURVE"
)

const EvtArrayBuffer = "ARRAY_BUFFER"

const (
	thermalMinK = 0.0
	thermalMaxK = 300.0

	thermalTauS = 3.5

	gradientKPerMW  = 0.06
	breakawayKPerMW = 0.11
	solenoidKPerA2  = 0.004

	thermalNoiseFraction = 0.003

	defaultSweepFromK  = 0.0
	defaultSweepToK    = 297.0
	defaultSweepStepK  = 3.0
	defaultSweepDwellS = 0.15

	maxSolenoidCurrentA = 1.0

	solenoidOePerAmp = 650.0
	hc0Oe            = 306.0

	rodDiameterM = 0.00435
	tapGapM      = 0.05

	thermometerBaseCurrentUA  = 10.0
	thermocoupleSeebeckUVPerK = 16.0

	telemetryTickDivisor = 3

	sweepEpsK         = 1e-9
	thermometerFloorK = 0.8
)
const (
	heaterResistanceOhm   = 120.0
	heaterPowerPerKW      = 1.5e-5
	heaterMinActivePowerW = 5e-5
	breakawayTempK        = 80.0
	breakawayPowerW       = 5e-4
	gradientTempMinK      = breakawayTempK
	gradientTempMaxK      = 300.0
	maxGradientPowerW     = heaterPowerPerKW * (gradientTempMaxK - breakawayTempK)
)

const (
	lorenzNumber     = 2.44e-8
	lambdaPhMax      = 8.0
	lambdaPhHalfK    = 50.0
	scGapRatio       = 1.764
	lambdaFloorK     = 1.0
	rhoComplianceOhm = 100.0
)

const (
	curvePointCount = 100
	curveMinK       = 0.0
	curveStepK      = 3.0
	curveMaxK       = 300.0
)

var (
	sampleAreaM2     = math.Pi * math.Pow(rodDiameterM/2, 2)
	geometryFactorCm = (sampleAreaM2 * 1e4) / (tapGapM * 100)
)

type SampleConfig struct {
	ID     int
	Name   string
	Tc0K   float64
	Rho0   float64
	A      float64
	B      float64
	T0     float64
	WidthK float64
}

var sampleConfigs = [...]SampleConfig{
	{1, "Curve 1 (Metallic, Tc=90K)", 90.0, 5.0, 0.10, 0.0, 1.0, 2.0},
	{2, "Curve 2 (Mild upturn, Tc=72K)", 72.0, 10.0, 0.12, 15.0, 45.0, 2.0},
	{3, "Curve 3 (Small peak, Tc=58K)", 58.0, 15.0, 0.14, 45.0, 35.0, 2.0},
	{4, "Curve 4 (Peak ~50 mOhm*cm)", 46.0, 20.0, 0.16, 120.0, 28.0, 2.0},
	{5, "Curve 5 (Peak ~100 mOhm*cm)", 35.0, 25.0, 0.18, 320.0, 22.0, 2.0},
	{6, "Curve 6 (Peak ~200 mOhm*cm)", 26.0, 30.0, 0.20, 950.0, 17.5, 2.0},
	{7, "Curve 7 (Peak ~600 mOhm*cm)", 17.0, 35.0, 0.22, 2800.0, 14.5, 1.8},
	{8, "Curve 8 (Strongly Insulating)", 0.0, 40.0, 0.24, 6500.0, 12.0, 2.0},
}

func sampleAt(index int) SampleConfig {
	if index < 0 || index >= len(sampleConfigs) {
		return sampleConfigs[0]
	}
	return sampleConfigs[index]
}

func smoothstep(t float64) float64 {
	c := clamp(t, 0, 1)
	return c * c * (3 - 2*c)
}

func fieldScale(fieldOe float64) float64 {
	h := math.Max(0, fieldOe)
	if h >= hc0Oe {
		return 0
	}
	return math.Sqrt(1 - h/hc0Oe)
}

func zeroResistanceK(fieldOe float64, s SampleConfig) float64 { return s.Tc0K * fieldScale(fieldOe) }

func isSuperconductingFor(fieldOe, tK float64, s SampleConfig) bool {
	tc := zeroResistanceK(fieldOe, s)
	return tc > 0 && tK < tc
}

func criticalFieldOeFor(tK float64, s SampleConfig) float64 {
	if !(s.Tc0K > 0) || !(tK < s.Tc0K) {
		return 0
	}
	r := math.Max(0, tK) / s.Tc0K
	return math.Max(0, hc0Oe*(1-r*r))
}

func normalResistivityMOhmCm(tK float64, s SampleConfig) float64 {
	t := math.Max(tK, 0)
	loc := 0.0
	if s.B > 0 && s.T0 > 0 {
		loc = s.B * math.Exp(-t/s.T0)
	}
	return s.Rho0 + s.A*t + loc
}

func normalResistivityOhmCm(tK float64, s SampleConfig) float64 {
	return normalResistivityMOhmCm(tK, s) * 1e-3
}

func transitionSwitch(tK, tcK, widthK float64) float64 {
	if tcK <= 0 {
		return 1.0
	}
	w := math.Max(widthK, 0.1)
	x := (tK - tcK) / w
	if x >= 0 {
		return 1.0 / (1.0 + math.Exp(-x))
	}
	e := math.Exp(x)
	return e / (1.0 + e)
}

func sampleResistivityOhmCm(tK, fieldOe float64, s SampleConfig) float64 {
	k := fieldScale(fieldOe)
	tcEff := s.Tc0K * k
	return transitionSwitch(tK, tcEff, s.WidthK*math.Max(k, 0.1)) * normalResistivityOhmCm(tK, s)
}

func resistanceFromResistivity(rhoOhmCm float64) float64 { return rhoOhmCm / geometryFactorCm }

func fermiIntegral(x float64) float64 {
	if x >= 1 {
		sum := 0.0
		for k := 1; k <= 60; k++ {
			term := math.Exp(-float64(k)*x) / float64(k*k)
			if k%2 == 1 {
				sum += term
			} else {
				sum -= term
			}
			if term < 1e-16 {
				break
			}
		}
		return sum
	}
	const zMax = 40.0
	const n = 800
	h := zMax / n
	g := func(z float64) float64 { return z / (1 + math.Exp(z+x)) }
	s := g(0) + g(zMax)
	for i := 1; i < n; i++ {
		w := 2.0
		if i%2 == 1 {
			w = 4.0
		}
		s += g(float64(i)*h) * w
	}
	return s * h / 3
}

func geilikmanKresinF(x float64) float64 {
	xx := math.Max(0, x)
	return 2*fermiIntegral(xx) + 2*xx*math.Log1p(math.Exp(-xx)) + (xx*xx)/(1+math.Exp(xx))
}

var gkF0 = math.Pi * math.Pi / 6

func geilikmanKresinRatio(tK, tcK float64) float64 {
	if !(tcK > 0) || tK >= tcK {
		return 1
	}
	if !(tK > 0) {
		return 0
	}
	gap := scGapRatio * tcK * math.Sqrt(math.Max(0, 1-tK/tcK))
	x := gap / tK
	if x > 45 {
		return 0
	}
	return clamp(geilikmanKresinF(x)/gkF0, 0, 1)
}

func phononLambda(tK float64) float64 {
	t := math.Max(0, tK)
	return lambdaPhMax * t / (t + lambdaPhHalfK)
}

func electronicLambdaNormal(tK float64, s SampleConfig) float64 {
	t := math.Max(0, tK)
	rhoM := normalResistivityOhmCm(t, s) / 100
	return lorenzNumber * t / rhoM
}

func thermalLambdaWmK(tK float64, sc bool, fieldOe float64, s SampleConfig) float64 {
	t := math.Max(tK, lambdaFloorK)
	e := electronicLambdaNormal(t, s)
	if sc {
		e *= geilikmanKresinRatio(t, zeroResistanceK(fieldOe, s))
	}
	return phononLambda(t) + e
}

func deltaTFor(powerW, lambda float64) float64 {
	if !(powerW > 0) || !(lambda > 0) {
		return 0
	}
	return (powerW * tapGapM) / (lambda * sampleAreaM2)
}

type heaterSupply struct {
	VoltageV, CurrentA, PowerW float64
}

func supplyForPower(p float64) heaterSupply {
	v := math.Sqrt(math.Max(0, p) * heaterResistanceOhm)
	i := v / heaterResistanceOhm
	return heaterSupply{VoltageV: v, CurrentA: i, PowerW: v * i}
}

func gradientSupply(on bool, tempK float64) heaterSupply {
	if !on {
		return heaterSupply{}
	}
	drive := math.Max(0, tempK-breakawayTempK)
	return supplyForPower(math.Max(heaterMinActivePowerW, heaterPowerPerKW*drive))
}

func breakawaySupply(on bool) heaterSupply {
	if !on {
		return heaterSupply{}
	}
	return supplyForPower(breakawayPowerW)
}

type ThermalFrame struct {
	Phase               string  `json:"phase"`
	TimeS               float64 `json:"timeS"`
	TemperatureK        float64 `json:"temperatureK"`
	BaseTemperatureSetK float64 `json:"baseTemperatureSetK"`
	TargetTemperatureK  float64 `json:"targetTemperatureK"`
	EffectiveTargetK    float64 `json:"effectiveTargetK"`

	SampleIndex int `json:"sampleIndex"`

	FieldOe           float64 `json:"fieldOe"`
	CriticalFieldOe   float64 `json:"criticalFieldOe"`
	IsSuperconducting bool    `json:"isSuperconducting"`
	State             string  `json:"state"`

	Rho           *float64 `json:"rho,omitempty"`
	ResistanceOhm *float64 `json:"resistanceOhm,omitempty"`
	Overload      bool     `json:"overload"`

	GradientHeaterOn  bool    `json:"gradientHeaterOn"`
	GradientTempK     float64 `json:"gradientTempK"`
	GradientPowerMW   float64 `json:"gradientPowerMW"`
	BreakawayHeaterOn bool    `json:"breakawayHeaterOn"`
	BreakawayPowerMW  float64 `json:"breakawayPowerMW"`
	PowerW            float64 `json:"powerW"`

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

type ThermalPoint struct {
	ID           int      `json:"id"`
	TemperatureK float64  `json:"temperatureK"`
	SetpointK    float64  `json:"setpointK"`
	PowerW       float64  `json:"powerW"`
	PowerMW      float64  `json:"powerMW"`
	DeltaTK      float64  `json:"deltaTK"`
	LambdaWmK    float64  `json:"lambdaWmK"`
	FieldOe      float64  `json:"fieldOe"`
	Rho          *float64 `json:"rho,omitempty"`
	Overload     bool     `json:"overload"`
	State        string   `json:"state"`
}

type ArrayBufferEvent struct {
	Type string          `json:"type"`
	Data string          `json:"data"`
	Aux  string          `json:"aux"`
	Meta ArrayBufferMeta `json:"meta"`
}

type ArrayBufferMeta struct {
	Reason            string  `json:"reason"`
	SampleIndex       int     `json:"sampleIndex"`
	RunIndex          int     `json:"runIndex"`
	Points            int     `json:"points"`
	TMinK             float64 `json:"tMinK"`
	TMaxK             float64 `json:"tMaxK"`
	FieldOe           float64 `json:"fieldOe"`
	PowerW            float64 `json:"powerW"`
	GradientHeaterOn  bool    `json:"gradientHeaterOn"`
	BreakawayHeaterOn bool    `json:"breakawayHeaterOn"`
}

type thermalCommand struct {
	TemperatureK       *float64 `json:"temperatureK"`
	TargetTemperatureK *float64 `json:"targetTemperatureK"`
	BaseTempK          *float64 `json:"baseTemperatureK"`

	On       *bool    `json:"on"`
	Enabled  *bool    `json:"enabled"`
	CurrentA *float64 `json:"currentA"`

	GradientHeaterOn *bool    `json:"gradientHeaterOn"`
	GradientTempK    *float64 `json:"gradientTempK"`

	BreakawayHeaterOn *bool `json:"breakawayHeaterOn"`

	SolenoidCurrentA *float64 `json:"solenoidCurrentA"`

	SampleIndex *int `json:"sampleIndex"`
	RunIndex    *int `json:"runIndex"`

	X *string `json:"x"`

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

type ThermalSimulator struct {
	phase     string
	prevPhase string
	timeS     float64

	temperatureK        float64
	baseTemperatureSetK float64
	sweepSetpointK      float64

	sampleIndex int

	gradientHeaterOn  bool
	gradientTempK     float64
	breakawayHeaterOn bool

	solenoidCurrentA float64

	sweepFromK         float64
	sweepToK           float64
	sweepStepK         float64
	sweepDwellS        float64
	sweepDwellElapsedS float64
	sweepDirection     float64

	nextPointID int
	tickCount   uint64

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

		gradientTempK: gradientTempMinK,

		sweepFromK:     defaultSweepFromK,
		sweepToK:       defaultSweepToK,
		sweepStepK:     defaultSweepStepK,
		sweepDwellS:    defaultSweepDwellS,
		sweepDirection: 1,
		nextPointID:    1,
		rng:            rand.New(rand.NewSource(time.Now().UnixNano())),
	}
}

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

func (sim *ThermalSimulator) fieldOe() float64 { return sim.solenoidCurrentA * solenoidOePerAmp }

func (sim *ThermalSimulator) activeSetpointK() float64 {
	if sim.phase == PhaseSweeping {
		return sim.sweepSetpointK
	}
	return sim.baseTemperatureSetK
}

func (sim *ThermalSimulator) effectiveTargetK() float64 {
	target := sim.activeSetpointK()
	target += gradientKPerMW * gradientSupply(sim.gradientHeaterOn, sim.gradientTempK).PowerW * 1e3
	target += breakawayKPerMW * breakawaySupply(sim.breakawayHeaterOn).PowerW * 1e3
	target += solenoidKPerA2 * sim.solenoidCurrentA * sim.solenoidCurrentA
	return clamp(target, thermalMinK, thermalMaxK)
}

func (sim *ThermalSimulator) markManual() {
	if sim.phase != PhaseSweeping {
		sim.phase = PhaseManual
	}
}

func (sim *ThermalSimulator) setGradientTemp(v float64) {
	sim.gradientTempK = clamp(v, gradientTempMinK, gradientTempMaxK)
}

func (sim *ThermalSimulator) applyActuators(cmd thermalCommand) {
	if v := cmd.GradientHeaterOn; v != nil {
		sim.gradientHeaterOn = *v
	}
	if v := cmd.GradientTempK; v != nil {
		sim.setGradientTemp(*v)
	}
	if v := cmd.BreakawayHeaterOn; v != nil {
		sim.breakawayHeaterOn = *v
	}
	if v := cmd.SolenoidCurrentA; v != nil {
		sim.solenoidCurrentA = clamp(*v, 0, maxSolenoidCurrentA)
	}
	if v := cmd.SampleIndex; v != nil {
		sim.sampleIndex = clampIndex(*v)
	}
	if v := firstFloat(cmd.TemperatureK, cmd.TargetTemperatureK, cmd.BaseTempK); v != nil {
		sim.baseTemperatureSetK = clamp(*v, thermalMinK, thermalMaxK)
	}
}

func clampIndex(i int) int {
	if i < 0 || i >= len(sampleConfigs) {
		return 0
	}
	return i
}

func (sim *ThermalSimulator) HandleMessage(msgType string, raw json.RawMessage) {
	var cmd thermalCommand
	if payload := ExtractPayload(raw); len(payload) > 0 {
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
		if t := firstFloat(cmd.GradientTempK, cmd.TemperatureK); t != nil {
			sim.setGradientTemp(*t)
		}
		sim.markManual()

	case thermalCmdSetBreakawayHeater:
		if on := firstBool(cmd.On, cmd.Enabled, cmd.BreakawayHeaterOn); on != nil {
			sim.breakawayHeaterOn = *on
		}
		sim.markManual()

	case thermalCmdSetSolenoidCurrent:
		v := firstFloat(cmd.CurrentA, cmd.SolenoidCurrentA)
		if v == nil {
			return
		}
		sim.solenoidCurrentA = clamp(*v, 0, maxSolenoidCurrentA)
		sim.markManual()

	case thermalCmdSetSample:
		if cmd.SampleIndex != nil {
			sim.sampleIndex = clampIndex(*cmd.SampleIndex)
		}

	case thermalCmdSyncState:
		sim.applyActuators(cmd)
		sim.markManual()

	case thermalCmdStartSweep:
		sim.startSweep(cmd)

	case thermalCmdStop:
		sim.stopSweep()

	case thermalCmdRecordPoint:
		sim.queuePointAtCurrentState()

	case thermalCmdGetCurve:
		sim.applyActuators(cmd)
		sim.emitCurveBuffer(thermalCmdGetCurve, cmd)

	case thermalCmdReset:
		sim.resetAll()
	}
}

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

	sim.emitCurveBuffer(thermalCmdStartSweep, cmd)
}

func (sim *ThermalSimulator) stopSweep() {
	if sim.phase == PhaseSweeping {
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
	sim.gradientTempK = gradientTempMinK
	sim.breakawayHeaterOn = false
	sim.solenoidCurrentA = 0
	sim.sweepFromK = defaultSweepFromK
	sim.sweepToK = defaultSweepToK
	sim.sweepStepK = defaultSweepStepK
	sim.sweepDwellS = defaultSweepDwellS
	sim.sweepDwellElapsedS = 0
	sim.sweepDirection = 1
	sim.nextPointID = 1
}

func (sim *ThermalSimulator) Tick(dt float64) (any, bool) {
	sim.tickCount++
	sim.timeS += dt

	stepPending := false
	sweepFinished := false

	if sim.phase == PhaseSweeping {
		sim.sweepDwellElapsedS += dt
		if sim.sweepDwellElapsedS >= sim.sweepDwellS {
			sim.sweepDwellElapsedS = 0
			stepPending = true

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

	targetK := sim.effectiveTargetK()
	alpha := 1 - math.Exp(-dt/thermalTauS)
	sim.temperatureK += (targetK - sim.temperatureK) * alpha
	sim.temperatureK = clamp(sim.temperatureK, thermalMinK, thermalMaxK)

	m := sim.measure()

	if sweepFinished {
		sim.baseTemperatureSetK = clamp(sim.sweepToK, thermalMinK, thermalMaxK)
		sim.phase = PhaseManual
		sim.sweepDwellElapsedS = 0
		sim.emit(EvtSweepComplete, map[string]any{
			"fromK":  sim.sweepFromK,
			"toK":    sim.sweepToK,
			"stepK":  sim.sweepStepK,
			"dwellS": sim.sweepDwellS,
			"points": curvePointCount,
		})
	}

	frame := sim.buildFrame(m)

	phaseChanged := sim.phase != sim.prevPhase
	if phaseChanged {
		sim.emit(EvtPhaseChange, map[string]any{"phase": sim.phase, "previous": sim.prevPhase})
		sim.prevPhase = sim.phase
	}

	send := phaseChanged || stepPending || sweepFinished ||
		sim.tickCount%telemetryTickDivisor == 0

	return StateEnvelope{Type: EvtState, Data: frame}, send
}

type thermalEval struct {
	fieldOe     float64
	critFieldOe float64
	sc          bool
	rhoOhmCm    float64
	overload    bool
	resistance  float64
	lambda      float64
	deltaT      float64
	supply      heaterSupply
}

func (sim *ThermalSimulator) evalAt(tK float64) thermalEval {
	s := sampleAt(sim.sampleIndex)
	h := sim.fieldOe()
	sc := isSuperconductingFor(h, tK, s)
	rho := sampleResistivityOhmCm(tK, h, s)
	supply := gradientSupply(sim.gradientHeaterOn, sim.gradientTempK)
	lambda := thermalLambdaWmK(tK, sc, h, s)
	return thermalEval{
		fieldOe:     h,
		critFieldOe: criticalFieldOeFor(tK, s),
		sc:          sc,
		rhoOhmCm:    rho,
		overload:    !sc && rho > rhoComplianceOhm,
		resistance:  resistanceFromResistivity(rho),
		lambda:      lambda,
		deltaT:      deltaTFor(supply.PowerW, lambda),
		supply:      supply,
	}
}

func stateLabel(sc bool) string {
	if sc {
		return "SC"
	}
	return "N"
}

type thermalMeasurement struct {
	thermalEval
	readingK       float64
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
	reading := math.Max(thermometerFloorK, sim.temperatureK*noise)

	e := sim.evalAt(sim.temperatureK)

	thermocoupleUV := e.deltaT * thermocoupleSeebeckUVPerK
	thermometerUA := thermometerBaseCurrentUA
	thermometerOhm := 100 + 2000/reading

	heaterPercent := 100 * e.supply.PowerW / maxGradientPowerW
	if sim.breakawayHeaterOn {
		heaterPercent += 100 * breakawayPowerW / maxGradientPowerW
	}

	return thermalMeasurement{
		thermalEval:    e,
		readingK:       reading,
		thermocoupleUV: thermocoupleUV,
		thermometerOhm: thermometerOhm,
		thermometerUA:  thermometerUA,
		v727mV:         e.supply.VoltageV * 1000.0,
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
	var rho *float64
	if !m.overload {
		r := m.rhoOhmCm
		rho = &r
	}
	point := ThermalPoint{
		ID:           sim.nextPointID,
		TemperatureK: m.readingK,
		SetpointK:    sim.activeSetpointK(),
		PowerW:       m.supply.PowerW,
		PowerMW:      m.supply.PowerW * 1e3,
		DeltaTK:      m.deltaT,
		LambdaWmK:    m.lambda,
		FieldOe:      m.fieldOe,
		Rho:          rho,
		Overload:     m.overload,
		State:        stateLabel(m.sc),
	}
	sim.nextPointID++
	sim.emit(EvtPointRecorded, point)
}

func (sim *ThermalSimulator) buildFrame(m thermalMeasurement) ThermalFrame {
	progress := 0.0
	if span := sim.sweepToK - sim.sweepFromK; math.Abs(span) > sweepEpsK {
		progress = clamp((sim.sweepSetpointK-sim.sweepFromK)/span, 0, 1)
	}

	var rho, res *float64
	if !m.overload {
		r, rr := m.rhoOhmCm, m.resistance
		rho, res = &r, &rr
	}

	return ThermalFrame{
		Phase:               sim.phase,
		TimeS:               sim.timeS,
		TemperatureK:        m.readingK,
		BaseTemperatureSetK: sim.baseTemperatureSetK,
		TargetTemperatureK:  sim.activeSetpointK(),
		EffectiveTargetK:    sim.effectiveTargetK(),

		SampleIndex: sim.sampleIndex,

		FieldOe:           m.fieldOe,
		CriticalFieldOe:   m.critFieldOe,
		IsSuperconducting: m.sc,
		State:             stateLabel(m.sc),

		Rho:           rho,
		ResistanceOhm: res,
		Overload:      m.overload,

		GradientHeaterOn:  sim.gradientHeaterOn,
		GradientTempK:     sim.gradientTempK,
		GradientPowerMW:   m.supply.PowerW * 1e3,
		BreakawayHeaterOn: sim.breakawayHeaterOn,
		BreakawayPowerMW:  breakawaySupply(sim.breakawayHeaterOn).PowerW * 1e3,
		PowerW:            m.supply.PowerW,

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

func curveGrid() []float64 {
	xs := make([]float64, curvePointCount)
	for i := range xs {
		xs[i] = curveMinK + float64(i)*curveStepK
	}
	return xs
}

func formatBufferValue(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', 9, 64)
}

func joinChannel(key string, vals []float64) string {
	var b strings.Builder
	b.WriteString(key)
	b.WriteByte(':')
	for i, v := range vals {
		if i > 0 {
			b.WriteByte('#')
		}
		b.WriteString(formatBufferValue(v))
	}
	return b.String()
}

func (sim *ThermalSimulator) buildCurve(xs []float64) (data, aux string, meta ArrayBufferMeta) {
	ys := make([]float64, len(xs))
	hs := make([]float64, len(xs))
	ps := make([]float64, len(xs))
	dts := make([]float64, len(xs))
	states := make([]string, len(xs))
	for i, t := range xs {
		e := sim.evalAt(t)
		if e.overload {
			ys[i] = math.NaN()
		} else {
			ys[i] = e.rhoOhmCm
		}
		hs[i] = e.fieldOe
		ps[i] = e.supply.PowerW
		dts[i] = e.deltaT
		states[i] = stateLabel(e.sc)
	}

	data = FormatYPayload(ys)
	aux = strings.Join([]string{
		joinChannel("x", xs),
		joinChannel("h_oe", hs),
		joinChannel("p_w", ps),
		joinChannel("dt_k", dts),
		"state:" + strings.Join(states, "#"),
	}, "\n")

	supply := gradientSupply(sim.gradientHeaterOn, sim.gradientTempK)
	meta = ArrayBufferMeta{
		SampleIndex:       sim.sampleIndex,
		Points:            len(xs),
		TMinK:             curveMinK,
		TMaxK:             curveMaxK,
		FieldOe:           sim.fieldOe(),
		PowerW:            supply.PowerW,
		GradientHeaterOn:  sim.gradientHeaterOn,
		BreakawayHeaterOn: sim.breakawayHeaterOn,
	}
	return data, aux, meta
}

func (sim *ThermalSimulator) emitCurveBuffer(reason string, cmd thermalCommand) {
	xs := curveGrid()
	if cmd.X != nil {
		parsed, err := ParseXPayload(*cmd.X)
		if err != nil {
			sim.emit("ERROR", map[string]any{"reason": reason, "message": "invalid x payload: " + err.Error()})
			return
		}
		xs = parsed
	}
	runIndex := 0
	if cmd.RunIndex != nil && *cmd.RunIndex >= 0 {
		runIndex = *cmd.RunIndex
	}

	data, aux, meta := sim.buildCurve(xs)
	meta.Reason = reason
	meta.RunIndex = runIndex
	sim.events = append(sim.events, ArrayBufferEvent{Type: EvtArrayBuffer, Data: data, Aux: aux, Meta: meta})
}
