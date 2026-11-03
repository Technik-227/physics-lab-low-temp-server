package simulator

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// =============================================================================
//  Lab: "Thermal Conductivity of Lead in the Normal and Superconducting States"
//  Route: /ws/thermal   (see main.go)
//
//  Wire protocol (identical to /ws/schubnikov):
//    client -> server : {"type":"CMD_*","payload":{...},"seq":N}
//    server -> client : {"type":"STATE","payload":{ ...frame..., "ack":N }}
//
//  Commands: CMD_SET_FIELD {fieldH} | CMD_SET_CURVE {curve} |
//            CMD_START_SWEEP {curve,mode,fieldH} | CMD_STEP | CMD_STOP | CMD_RESET |
//            CMD_GET_CURVE {temperatures?}   (reference dataset, instructor tooling)
//
//  Physics
//    lambda = lambda_e + lambda_p.  The measured lambda(T) is served from the
//    benchmark dataset (blue = superconducting, orange = normal / field-induced
//    normal state).  Normal state: lambda_e = L0*T/rho (Wiedemann-Franz).
//    Superconducting state: lambda_e is reduced by the Geilikman-Kresin factor
//    lambda_es/lambda_en = F(T/Tc); the remainder is the phonon channel.
//    State selection:  SC  <=>  T < Tc  and  H < Hc(T) = Hc0 (1 - (T/Tc)^2).
//
//  Measurement model (what a student reads off the instruments):
//    P  = U*I    gradient-heater power
//    dT = U_tc / S_tc   differential thermocouple (S_tc = 12 uV/K)
//    lambda = P*l / (dT*S),  S = pi d^2/4,  d = 4.35 mm,  l = 50 mm
// =============================================================================

const (
	pbTcK = 7.2 // Pb transition temperature, K

	hc0Oe               = 306.0 // thermodynamic critical field at T = 0, Oe
	solenoidOePerAmp    = 650.0 // solenoid constant, Oe/A
	maxSolenoidCurrentA = 1.0

	rodDiameterM = 0.00435 // rod diameter, m
	tapGapM      = 0.05    // distance between thermocouple taps, m

	lorenzNumber              = 2.445e-8 // W*Ohm/K^2
	scGapRatio                = 2.15     // Delta(0)/(k_B Tc) for Pb
	thermocoupleSeebeckUVPerK = 12.0     // uV/K
	heaterResistanceOhm       = 120.0
	telemetryTickDivisor      = 3 // 60 Hz tick -> 20 Hz telemetry

	pbDatasetPoints = 100
	pbDatasetStepK  = 0.1

	pbBathK           = 4.2 // helium bath, K
	pbSweepStartK     = 1.0 // lowest reachable (sorption pump), K
	pbSweepEndK       = 9.9
	pbSweepStepK      = 0.1
	pbSweepPoints     = 90 // 1.0 ... 9.9 K in 0.1 K steps
	pbSweepRateKPerS  = 0.5
	pbCooldownS       = 3.0
	pbBreakawayBaseW  = 1.0e-3
	pbBreakawayWPerK  = 2.0e-3
	pbDeltaFracMin    = 0.03 // dT / T window used by the (virtual) operator
	pbDeltaFracSpan   = 0.04
	pbThermometerOhm0 = 100.0
	pbThermometerK    = 2000.0
	pbEps             = 1e-9
	pbMaxCurveXs      = 2000
)

const (
	pbPhaseIdle      = "IDLE"
	pbPhaseCooling   = "COOLING"
	pbPhaseMeasuring = "MEASURING"
	pbPhaseCompleted = "COMPLETED"

	pbModeContinuous = "continuous"
	pbModeDiscrete   = "discrete"

	pbEvtState         = "STATE"
	pbEvtSweepComplete = "SWEEP_COMPLETE"
	pbEvtCurveData     = "CURVE_DATA"
)

var sampleAreaM2 = math.Pi * math.Pow(rodDiameterM/2, 2)

// pbFieldOptions are the discrete solenoid settings (Oe); index+1 is the curve id.
var pbFieldOptions = [...]float64{0, 200, 240, 270, 300, 350}

func pbClamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func pbCurveForField(h float64) int {
	best, bd := 0, math.Inf(1)
	for i, f := range pbFieldOptions {
		if d := math.Abs(f - h); d < bd {
			best, bd = i, d
		}
	}
	return best + 1
}

func pbFieldForCurve(curve int) float64 {
	if curve < 1 || curve > len(pbFieldOptions) {
		return pbFieldOptions[0]
	}
	return pbFieldOptions[curve-1]
}

// pbGridK returns the i-th sweep temperature (exactly on the dataset knots).
func pbGridK(i int) float64 { return float64(10+i) / 10.0 }

// ---------------------------------------------------------------------------
//  Benchmark dataset  (T = 0.0 ... 9.9 K, 0.1 K step; W/(m*K))
// ---------------------------------------------------------------------------

var pbLambdaSCTable = [pbDatasetPoints]float64{
	0.00, 6.54, 13.08, 19.60, 26.10, 32.54, 38.91, 45.18, 51.34, 57.36,
	63.22, 68.89, 74.37, 79.62, 84.63, 89.38, 93.85, 98.02, 101.88, 105.41,
	108.60, 111.43, 113.89, 115.97, 117.65, 118.94, 119.82, 120.29, 120.34, 119.97,
	119.18, 117.96, 116.33, 114.28, 111.82, 108.96, 105.71, 102.08, 98.09, 93.74,
	89.06, 84.07, 78.78, 73.23, 67.43, 61.40, 62.00, 59.39, 56.90, 54.54,
	52.30, 50.17, 48.14, 46.22, 44.40, 42.67, 41.03, 39.47, 37.99, 36.59,
	35.26, 34.00, 32.80, 31.66, 30.58, 29.56, 28.58, 27.66, 26.78, 25.95,
	25.16, 24.41, 23.70, 23.03, 22.39, 21.78, 21.21, 20.66, 20.15, 19.66,
	19.20, 18.76, 18.34, 17.95, 17.58, 17.22, 16.89, 16.57, 16.27, 15.98,
	15.71, 15.45, 15.21, 14.98, 14.76, 14.55, 14.35, 14.16, 13.98, 13.81,
}

var pbLambdaNTable = [pbDatasetPoints]float64{
	0.00, 0.01, 0.02, 0.05, 0.09, 0.16, 0.25, 0.37, 0.52, 0.72,
	0.95, 1.23, 1.57, 1.96, 2.41, 2.94, 3.53, 4.21, 4.96, 5.80,
	6.73, 7.75, 8.87, 10.09, 11.42, 12.85, 14.40, 16.06, 17.84, 19.74,
	21.76, 23.90, 26.17, 28.56, 31.08, 33.72, 36.49, 39.38, 42.41, 45.56,
	48.84, 52.25, 55.79, 59.46, 63.25, 67.18, 62.00, 59.39, 56.90, 54.54,
	52.30, 50.17, 48.14, 46.22, 44.40, 42.67, 41.03, 39.47, 37.99, 36.59,
	35.26, 34.00, 32.80, 31.66, 30.58, 29.56, 28.58, 27.66, 26.78, 25.95,
	25.16, 24.41, 23.70, 23.03, 22.39, 21.78, 21.21, 20.66, 20.15, 19.66,
	19.20, 18.76, 18.34, 17.95, 17.58, 17.22, 16.89, 16.57, 16.27, 15.98,
	15.71, 15.45, 15.21, 14.98, 14.76, 14.55, 14.35, 14.16, 13.98, 13.81,
}

// pbSlopes holds the monotone-cubic (Fritsch-Carlson / PCHIP) node slopes.
type pbSlopes [pbDatasetPoints]float64

var pbSlopesSC, pbSlopesN pbSlopes

func init() {
	pbSlopesSC = pbBuildSlopes(&pbLambdaSCTable)
	pbSlopesN = pbBuildSlopes(&pbLambdaNTable)
}

func pbSign(v float64) float64 {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}

func pbBuildSlopes(y *[pbDatasetPoints]float64) pbSlopes {
	var d pbSlopes
	const n = pbDatasetPoints
	var m [n - 1]float64
	for i := 0; i < n-1; i++ {
		m[i] = (y[i+1] - y[i]) / pbDatasetStepK
	}
	for i := 1; i < n-1; i++ {
		if m[i-1]*m[i] <= 0 {
			d[i] = 0
		} else {
			d[i] = 2 * m[i-1] * m[i] / (m[i-1] + m[i])
		}
	}
	end := func(m0, m1 float64) float64 {
		t := (3*m0 - m1) / 2
		if pbSign(t) != pbSign(m0) {
			return 0
		}
		if pbSign(m0) != pbSign(m1) && math.Abs(t) > 3*math.Abs(m0) {
			return 3 * m0
		}
		return t
	}
	d[0] = end(m[0], m[1])
	d[n-1] = end(m[n-2], m[n-3])
	return d
}

// pbInterp evaluates a dataset column at temperature tK (clamped to the table).
// At a knot the tabulated value is returned exactly.
func pbInterp(y *[pbDatasetPoints]float64, d *pbSlopes, tK float64) float64 {
	x := pbClamp(tK, 0, float64(pbDatasetPoints-1)*pbDatasetStepK) / pbDatasetStepK
	i := int(math.Floor(x + pbEps))
	if i >= pbDatasetPoints-1 {
		return y[pbDatasetPoints-1]
	}
	t := x - float64(i)
	if t < pbEps {
		return y[i]
	}
	h := pbDatasetStepK
	t2, t3 := t*t, t*t*t
	h00 := 2*t3 - 3*t2 + 1
	h10 := t3 - 2*t2 + t
	h01 := -2*t3 + 3*t2
	h11 := t3 - t2
	return h00*y[i] + h10*h*d[i] + h01*y[i+1] + h11*h*d[i+1]
}

func pbLambdaSC(tK float64) float64 { return pbInterp(&pbLambdaSCTable, &pbSlopesSC, tK) }
func pbLambdaN(tK float64) float64  { return pbInterp(&pbLambdaNTable, &pbSlopesN, tK) }

// ---------------------------------------------------------------------------
//  Superconducting / normal state
// ---------------------------------------------------------------------------

func pbCriticalFieldOe(tK float64) float64 {
	if tK >= pbTcK {
		return 0
	}
	r := math.Max(0, tK) / pbTcK
	return hc0Oe * (1 - r*r)
}

func pbIsSuperconducting(tK, fieldOe float64) bool {
	return tK < pbTcK && fieldOe < pbCriticalFieldOe(tK)
}

func stateLabel(sc bool) string {
	if sc {
		return "SC"
	}
	return "N"
}

// ---------------------------------------------------------------------------
//  Geilikman-Kresin electronic reduction  lambda_es / lambda_en
// ---------------------------------------------------------------------------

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

// geilikmanKresinRatio returns lambda_ed^s / lambda_ed^n for a superconductor
// at temperature tK (BCS gap interpolation Delta(T) = Delta0 tanh(1.82 (Tc/T-1)^0.51)).
func geilikmanKresinRatio(tK, tcK float64) float64 {
	if !(tcK > 0) || tK >= tcK {
		return 1
	}
	if !(tK > 0) {
		return 0
	}
	gap := scGapRatio * tcK * math.Tanh(1.82*math.Pow(tcK/tK-1, 0.51))
	x := gap / tK
	if x > 45 {
		return 0
	}
	return pbClamp(geilikmanKresinF(x)/gkF0, 0, 1)
}

// pbComponents splits the dataset lambda into electronic and phonon channels.
// Normal state: all of lambda_n is electronic (rhoEff = L0*T/lambda_n, W-F law).
// Superconducting state: lambda_e = GK(T/Tc) * lambda_en, phonons carry the rest.
func pbComponents(tK float64, sc bool) (le, lp, rhoEffOhmM float64) {
	ln := pbLambdaN(tK)
	total := ln
	le = ln
	if sc {
		total = pbLambdaSC(tK)
		le = ln * geilikmanKresinRatio(tK, pbTcK)
	}
	lp = math.Max(0, total-le)
	if ln > 0 {
		rhoEffOhmM = lorenzNumber * tK / ln
	}
	return le, lp, rhoEffOhmM
}

// ---------------------------------------------------------------------------
//  Heaters / instruments
// ---------------------------------------------------------------------------

type heaterSupply struct {
	VoltageV, CurrentA, PowerW float64
}

func supplyForPower(p float64) heaterSupply {
	v := math.Sqrt(math.Max(0, p) * heaterResistanceOhm)
	i := v / heaterResistanceOhm
	return heaterSupply{VoltageV: v, CurrentA: i, PowerW: v * i}
}

func deltaTFor(powerW, lambda float64) float64 {
	if !(powerW > 0) || !(lambda > 0) {
		return 0
	}
	return (powerW * tapGapM) / (lambda * sampleAreaM2)
}

// pbDeltaFrac is the (deterministic) dT/T ratio the virtual operator uses at
// sweep index i; it varies between 3 % and 7 % so dT is not a trivial function of T.
func pbDeltaFrac(i int) float64 {
	x := math.Sin(float64(i)*12.9898+78.233) * 43758.5453
	return pbDeltaFracMin + pbDeltaFracSpan*(x-math.Floor(x))
}

func pbIndexForT(tK float64) int {
	i := int(math.Round((tK - pbSweepStartK) / pbSweepStepK))
	if i < 0 {
		return 0
	}
	if i >= pbSweepPoints {
		return pbSweepPoints - 1
	}
	return i
}

type pbMeas struct {
	sc       bool
	lambda   float64
	deltaT   float64
	supply   heaterSupply
	tcUV     float64
	lambdaE  float64
	lambdaP  float64
	rhoEffOm float64
}

// pbMeasure evaluates the experiment at (tK, fieldOe). With heaterOn the gradient
// heater delivers the power that produces dT = frac*T across the taps.
func pbMeasure(tK, fieldOe, frac float64, heaterOn bool) pbMeas {
	sc := pbIsSuperconducting(tK, fieldOe)
	lambda := pbLambdaN(tK)
	if sc {
		lambda = pbLambdaSC(tK)
	}
	le, lp, rho := pbComponents(tK, sc)
	m := pbMeas{sc: sc, lambda: lambda, lambdaE: le, lambdaP: lp, rhoEffOm: rho}
	if heaterOn && lambda > 0 {
		m.deltaT = frac * tK
		m.supply = supplyForPower(lambda * sampleAreaM2 * m.deltaT / tapGapM)
		m.tcUV = m.deltaT * thermocoupleSeebeckUVPerK
	}
	return m
}

// ---------------------------------------------------------------------------
//  Wire types
// ---------------------------------------------------------------------------

type pbEnvelope struct {
	Type    string `json:"type"`
	Payload any    `json:"payload"`
}

type pbPoint struct {
	Index             int     `json:"index"`
	Curve             int     `json:"curve"`
	TemperatureK      float64 `json:"temperatureK"`
	FieldH            float64 `json:"fieldH"`
	IsSuperconducting bool    `json:"isSuperconducting"`
	PowerMW           float64 `json:"powerMW"`
	VoltageV          float64 `json:"voltageV"`
	CurrentMA         float64 `json:"currentMA"`
	DeltaTK           float64 `json:"deltaTK"`
	ThermocoupleUV    float64 `json:"thermocoupleUV"`
	LambdaWmK         float64 `json:"lambdaWmK"`
}

type pbFrame struct {
	Ack   int64  `json:"ack"`
	Phase string `json:"phase"`
	Mode  string `json:"mode"`
	Curve int    `json:"curve"`

	FieldH            float64 `json:"fieldH"`
	SolenoidCurrentA  float64 `json:"solenoidCurrentA"`
	TemperatureK      float64 `json:"temperatureK"`
	CooldownProgress  float64 `json:"cooldownProgress"`
	Timestamp         float64 `json:"timestamp"`
	IsSuperconducting bool    `json:"isSuperconducting"`
	State             string  `json:"state"`

	GradientPowerMW    float64 `json:"gradientPowerMW"`
	GradientVoltageV   float64 `json:"gradientVoltageV"`
	GradientCurrentMA  float64 `json:"gradientCurrentMA"`
	BreakawayPowerMW   float64 `json:"breakawayPowerMW"`
	BreakawayVoltageV  float64 `json:"breakawayVoltageV"`
	BreakawayCurrentMA float64 `json:"breakawayCurrentMA"`

	DeltaTK        float64 `json:"deltaTK"`
	ThermocoupleUV float64 `json:"thermocoupleUV"`
	ThermometerOhm float64 `json:"thermometerOhm"`
	LambdaWmK      float64 `json:"lambdaWmK"`

	// diagnostic decomposition (not shown in the student UI)
	LambdaElectronicWmK float64 `json:"lambdaElectronicWmK"`
	LambdaPhononWmK     float64 `json:"lambdaPhononWmK"`
	WFResistivityOhmM   float64 `json:"wfResistivityOhmM"`

	Registered    int       `json:"registered"`
	Total         int       `json:"total"`
	SweepProgress float64   `json:"sweepProgress"`
	Points        []pbPoint `json:"points,omitempty"`
}

type pbCommand struct {
	Curve            *int      `json:"curve"`
	FieldH           *float64  `json:"fieldH"`
	FieldOe          *float64  `json:"fieldOe"`
	SolenoidCurrentA *float64  `json:"solenoidCurrentA"`
	Mode             *string   `json:"mode"`
	Temperatures     []float64 `json:"temperatures"`
}

func pbNormalizeCmd(t string) string {
	t = strings.ToUpper(strings.TrimSpace(t))
	return strings.TrimPrefix(t, "CMD_")
}

// ---------------------------------------------------------------------------
//  Simulator
// ---------------------------------------------------------------------------

type ThermalSimulator struct {
	phase string
	mode  string

	curve  int
	fieldH float64

	timeS            float64
	cooldownElapsedS float64
	tempK            float64
	nextIndex        int
	registered       int

	pending []pbPoint
	events  []any

	lastSeq   int64
	dirty     bool
	tickCount uint64
}

func NewThermalSimulator() LabSimulator {
	sim := &ThermalSimulator{mode: pbModeContinuous}
	sim.curve = 1
	sim.fieldH = pbFieldForCurve(1)
	sim.resetRun()
	return sim
}

func (sim *ThermalSimulator) DrainEvents() []any {
	if len(sim.events) == 0 {
		return nil
	}
	out := sim.events
	sim.events = nil
	return out
}

func (sim *ThermalSimulator) emit(t string, payload any) {
	sim.events = append(sim.events, pbEnvelope{Type: t, Payload: payload})
}

func (sim *ThermalSimulator) resetRun() {
	sim.phase = pbPhaseIdle
	sim.timeS = 0
	sim.cooldownElapsedS = 0
	sim.tempK = pbBathK
	sim.nextIndex = 0
	sim.registered = 0
	sim.pending = nil
}

func (sim *ThermalSimulator) canReconfigure() bool {
	return sim.phase == pbPhaseIdle || sim.phase == pbPhaseCompleted
}

func (sim *ThermalSimulator) setField(h float64) {
	if !sim.canReconfigure() {
		return
	}
	curve := pbCurveForField(h)
	if sim.phase == pbPhaseCompleted && curve != sim.curve {
		sim.resetRun()
	}
	sim.curve = curve
	sim.fieldH = pbFieldForCurve(curve)
}

func (sim *ThermalSimulator) HandleMessage(msgType string, raw json.RawMessage) {
	var env struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
		Seq     *int64          `json:"seq"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}
	if env.Seq != nil && *env.Seq > sim.lastSeq {
		sim.lastSeq = *env.Seq
	}
	sim.dirty = true

	var cmd pbCommand
	body := []byte(env.Payload)
	if len(body) == 0 || string(body) == "null" {
		body = raw
	}
	_ = json.Unmarshal(body, &cmd)

	switch pbNormalizeCmd(msgType) {
	case "SET_FIELD":
		if v := pbFieldArg(cmd); v != nil {
			sim.setField(*v)
		}
	case "SET_CURVE":
		if cmd.Curve != nil {
			sim.setField(pbFieldForCurve(*cmd.Curve))
		}
	case "START_SWEEP":
		sim.startSweep(cmd)
	case "STEP":
		sim.stepDiscrete()
	case "STOP", "RESET":
		sim.resetRun()
	case "GET_CURVE":
		sim.emitCurveData(cmd)
	}
}

func pbFieldArg(c pbCommand) *float64 {
	switch {
	case c.FieldH != nil:
		return c.FieldH
	case c.FieldOe != nil:
		return c.FieldOe
	case c.SolenoidCurrentA != nil:
		v := *c.SolenoidCurrentA * solenoidOePerAmp
		return &v
	}
	return nil
}

func (sim *ThermalSimulator) startSweep(cmd pbCommand) {
	if sim.phase != pbPhaseIdle {
		return
	}
	if v := pbFieldArg(cmd); v != nil {
		sim.setField(*v)
	} else if cmd.Curve != nil {
		sim.setField(pbFieldForCurve(*cmd.Curve))
	}
	if cmd.Mode != nil {
		switch *cmd.Mode {
		case pbModeContinuous, pbModeDiscrete:
			sim.mode = *cmd.Mode
		}
	}
	sim.resetRun()
	sim.phase = pbPhaseCooling
}

func (sim *ThermalSimulator) stepDiscrete() {
	if sim.phase != pbPhaseMeasuring || sim.mode != pbModeDiscrete {
		return
	}
	if sim.nextIndex < pbSweepPoints {
		sim.tempK = pbGridK(sim.nextIndex)
		sim.registerPoint(sim.nextIndex)
		sim.nextIndex++
	}
	if sim.registered >= pbSweepPoints {
		sim.complete()
	}
}

func (sim *ThermalSimulator) registerPoint(i int) {
	t := pbGridK(i)
	m := pbMeasure(t, sim.fieldH, pbDeltaFrac(i), true)
	sim.pending = append(sim.pending, pbPoint{
		Index:             i,
		Curve:             sim.curve,
		TemperatureK:      t,
		FieldH:            sim.fieldH,
		IsSuperconducting: m.sc,
		PowerMW:           m.supply.PowerW * 1e3,
		VoltageV:          m.supply.VoltageV,
		CurrentMA:         m.supply.CurrentA * 1e3,
		DeltaTK:           m.deltaT,
		ThermocoupleUV:    m.tcUV,
		LambdaWmK:         m.lambda,
	})
	sim.registered++
}

func (sim *ThermalSimulator) complete() {
	sim.tempK = pbGridK(pbSweepPoints - 1)
	sim.phase = pbPhaseCompleted
	sim.emit(pbEvtSweepComplete, map[string]any{
		"curve":  sim.curve,
		"fieldH": sim.fieldH,
		"points": sim.registered,
	})
}

// FlushCommands is called by the connection loop right after inbound commands
// were dispatched, so the UI reacts without waiting for the next telemetry tick.
func (sim *ThermalSimulator) FlushCommands() (any, bool) {
	if !sim.dirty {
		return nil, false
	}
	sim.dirty = false
	frame := sim.buildFrame()
	sim.pending = nil
	return pbEnvelope{Type: pbEvtState, Payload: frame}, true
}

func (sim *ThermalSimulator) Tick(dt float64) (any, bool) {
	sim.tickCount++
	prev := sim.phase

	if sim.phase != pbPhaseIdle && sim.phase != pbPhaseCompleted {
		sim.timeS += dt
	}

	switch sim.phase {
	case pbPhaseCooling:
		sim.cooldownElapsedS += dt
		p := pbClamp(sim.cooldownElapsedS/pbCooldownS, 0, 1)
		sim.tempK = pbBathK + (pbSweepStartK-pbBathK)*smoothstep(p)
		if p >= 1 {
			sim.phase = pbPhaseMeasuring
			sim.tempK = pbGridK(0)
			sim.registerPoint(0)
			sim.nextIndex = 1
		}

	case pbPhaseMeasuring:
		if sim.mode == pbModeContinuous {
			sim.tempK = math.Min(sim.tempK+pbSweepRateKPerS*dt, pbSweepEndK)
			for sim.nextIndex < pbSweepPoints && sim.tempK >= pbGridK(sim.nextIndex)-pbEps {
				sim.registerPoint(sim.nextIndex)
				sim.nextIndex++
			}
			if sim.registered >= pbSweepPoints {
				sim.complete()
			}
		}
	}

	send := sim.phase != prev || len(sim.pending) > 0 || sim.tickCount%telemetryTickDivisor == 0
	frame := sim.buildFrame()
	if send {
		sim.pending = nil
		sim.dirty = false
	}
	return pbEnvelope{Type: pbEvtState, Payload: frame}, send
}

func (sim *ThermalSimulator) buildFrame() pbFrame {
	heaterOn := sim.phase == pbPhaseMeasuring
	m := pbMeasure(sim.tempK, sim.fieldH, pbDeltaFrac(pbIndexForT(sim.tempK)), heaterOn)

	pb := supplyForPower(0)
	if heaterOn {
		pb = supplyForPower(pbBreakawayBaseW + pbBreakawayWPerK*math.Max(0, sim.tempK-pbSweepStartK))
	}

	lambda, le, lp, rho := 0.0, 0.0, 0.0, 0.0
	if heaterOn {
		lambda, le, lp, rho = m.lambda, m.lambdaE, m.lambdaP, m.rhoEffOm
	}

	cool := 0.0
	switch sim.phase {
	case pbPhaseCooling:
		cool = pbClamp(sim.cooldownElapsedS/pbCooldownS, 0, 1)
	case pbPhaseMeasuring, pbPhaseCompleted:
		cool = 1
	}

	return pbFrame{
		Ack:   sim.lastSeq,
		Phase: sim.phase,
		Mode:  sim.mode,
		Curve: sim.curve,

		FieldH:            sim.fieldH,
		SolenoidCurrentA:  pbClamp(sim.fieldH/solenoidOePerAmp, 0, maxSolenoidCurrentA),
		TemperatureK:      sim.tempK,
		CooldownProgress:  cool,
		Timestamp:         sim.timeS,
		IsSuperconducting: m.sc,
		State:             stateLabel(m.sc),

		GradientPowerMW:    m.supply.PowerW * 1e3,
		GradientVoltageV:   m.supply.VoltageV,
		GradientCurrentMA:  m.supply.CurrentA * 1e3,
		BreakawayPowerMW:   pb.PowerW * 1e3,
		BreakawayVoltageV:  pb.VoltageV,
		BreakawayCurrentMA: pb.CurrentA * 1e3,

		DeltaTK:        m.deltaT,
		ThermocoupleUV: m.tcUV,
		ThermometerOhm: pbThermometerOhm0 + pbThermometerK/math.Max(sim.tempK, 0.5),
		LambdaWmK:      lambda,

		LambdaElectronicWmK: le,
		LambdaPhononWmK:     lp,
		WFResistivityOhmM:   rho,

		Registered:    sim.registered,
		Total:         pbSweepPoints,
		SweepProgress: float64(sim.registered) / float64(pbSweepPoints),
		Points:        append([]pbPoint(nil), sim.pending...),
	}
}

// emitCurveData serves the benchmark curves (and the curve of the current field
// setting) on the requested temperature grid -- default: the 0.1 K dataset grid.
func (sim *ThermalSimulator) emitCurveData(cmd pbCommand) {
	xs := cmd.Temperatures
	if len(xs) == 0 {
		xs = make([]float64, pbDatasetPoints)
		for i := range xs {
			xs[i] = float64(i) * pbDatasetStepK
		}
	}
	if len(xs) > pbMaxCurveXs {
		xs = xs[:pbMaxCurveXs]
	}
	sc := make([]float64, len(xs))
	nm := make([]float64, len(xs))
	sel := make([]float64, len(xs))
	flags := make([]bool, len(xs))
	for i, t := range xs {
		sc[i] = pbLambdaSC(t)
		nm[i] = pbLambdaN(t)
		flags[i] = pbIsSuperconducting(t, sim.fieldH)
		if flags[i] {
			sel[i] = sc[i]
		} else {
			sel[i] = nm[i]
		}
	}
	sim.emit(pbEvtCurveData, map[string]any{
		"curve":             sim.curve,
		"fieldH":            sim.fieldH,
		"temperatureK":      xs,
		"lambdaSC":          sc,
		"lambdaN":           nm,
		"lambdaSelected":    sel,
		"isSuperconducting": flags,
	})
}

// ---------------------------------------------------------------------------
//  Shared helpers kept for the other simulators in this package
// ---------------------------------------------------------------------------

const EvtArrayBuffer = "ARRAY_BUFFER"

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

func smoothstep(t float64) float64 {
	c := pbClamp(t, 0, 1)
	return c * c * (3 - 2*c)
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
