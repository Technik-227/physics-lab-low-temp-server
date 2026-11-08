package simulator

import (
	"encoding/json"
	"math"
	"sort"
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
//    benchmark dataset teploprovodnost_svintsa_K_T.csv (100 knots, 0 ... 10 K):
//      Kn_Normalzustand_W_mK          -> normal state          (curve 1, H = 300 Oe)
//      Ks_SupraleitenderZustand_W_mK  -> superconducting state (curve 2, H = 0)
//    Both columns coincide for T >= 4.646 K (the dataset transition point).
//    Normal state: lambda_e = L0*T/rho (Wiedemann-Franz).
//    Superconducting state: lambda_e is reduced by the Geilikman-Kresin factor
//    lambda_es/lambda_en = F(T/Tc); the remainder is the phonon channel.
//    State selection:  SC  <=>  T < Tt  and  H < Hc(T) = Hc0 (1 - (T/Tt)^2),
//    with Tt = pbTransitionK and Hc0 = the 300 Oe solenoid setting, so that the
//    300 Oe run is normal over the whole 0 ... 10 K range.
//
//  Measurement model (what a student reads off the instruments):
//    P  = U*I    gradient-heater power
//    dT = U_tc / S_tc   differential thermocouple (S_tc = 12 uV/K)
//    lambda = P*l / (dT*S),  S = pi d^2/4,  d = 4.35 mm,  l = 50 mm
// =============================================================================

const (
	// Dataset transition point: first knot where Ks == Kn (4.646 K in the CSV).
	pbTransitionK = 4.646

	hc0Oe               = 300.0 // field that suppresses superconductivity down to T = 0 (= highest solenoid setting), Oe
	solenoidOePerAmp    = 650.0 // solenoid constant, Oe/A
	maxSolenoidCurrentA = 1.0

	rodDiameterM = 0.00435 // rod diameter, m
	tapGapM      = 0.05    // distance between thermocouple taps, m

	lorenzNumber              = 2.445e-8 // W*Ohm/K^2
	scGapRatio                = 2.15     // Delta(0)/(k_B Tc) for Pb
	thermocoupleSeebeckUVPerK = 12.0     // uV/K
	heaterResistanceOhm       = 120.0
	telemetryTickDivisor      = 3 // 60 Hz tick -> 20 Hz telemetry

	// The sweep visits exactly the 100 dataset knots, T = 0.0 ... 10.0 K
	// (spacing 10/99 K, rounded to 1 mK in the CSV).
	pbDatasetPoints = 100

	pbBathK           = 4.2 // helium bath, K
	pbSweepStartK     = 0.0 // first dataset knot: both curves start at (0 K, 0 W/(m*K))
	pbSweepEndK       = 10.0
	pbSweepPoints     = pbDatasetPoints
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

// pbFieldOptions are the two solenoid settings (Oe); index+1 is the curve id:
//
//	curve 1 = normal state          = 300 Oe (field above Hc, superconductivity suppressed)
//	curve 2 = superconducting state =   0 Oe
//
// Keep in sync with CONDITION_FIELD_H in the frontend constants.js.
var pbFieldOptions = [...]float64{300, 0}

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

// pbGridK returns the i-th sweep temperature: exactly the i-th dataset knot.
func pbGridK(i int) float64 { return pbDatasetT[pbClampIndex(i)] }

func pbClampIndex(i int) int {
	if i < 0 {
		return 0
	}
	if i >= pbDatasetPoints {
		return pbDatasetPoints - 1
	}
	return i
}

// ---------------------------------------------------------------------------
//  Benchmark dataset  teploprovodnost_svintsa_K_T.csv  (100 knots; W/(m*K))
//  Generated verbatim from the CSV -- do not edit by hand.
// ---------------------------------------------------------------------------

// Temperatur_T_K  (K) -- non-uniform grid: i*10/99 rounded to 1 mK
var pbDatasetT = [pbDatasetPoints]float64{
	0.000, 0.101, 0.202, 0.303, 0.404, 0.505, 0.606, 0.707, 0.808, 0.909,
	1.010, 1.111, 1.212, 1.313, 1.414, 1.515, 1.616, 1.717, 1.818, 1.919,
	2.020, 2.121, 2.222, 2.323, 2.424, 2.525, 2.626, 2.727, 2.828, 2.929,
	3.030, 3.131, 3.232, 3.333, 3.434, 3.535, 3.636, 3.737, 3.838, 3.939,
	4.040, 4.141, 4.242, 4.343, 4.444, 4.545, 4.646, 4.747, 4.848, 4.949,
	5.051, 5.152, 5.253, 5.354, 5.455, 5.556, 5.657, 5.758, 5.859, 5.960,
	6.061, 6.162, 6.263, 6.364, 6.465, 6.566, 6.667, 6.768, 6.869, 6.970,
	7.071, 7.172, 7.273, 7.374, 7.475, 7.576, 7.677, 7.778, 7.879, 7.980,
	8.081, 8.182, 8.283, 8.384, 8.485, 8.586, 8.687, 8.788, 8.889, 8.990,
	9.091, 9.192, 9.293, 9.394, 9.495, 9.596, 9.697, 9.798, 9.899, 10.000,
}

// Kn_Normalzustand_W_mK  (normal state, curve 1; maximum 126.04 at 2.222 K)
var pbLambdaNTable = [pbDatasetPoints]float64{
	0.000, 9.090, 18.180, 27.270, 36.360, 45.350, 52.420, 59.490, 66.570, 73.640,
	80.610, 86.670, 92.730, 98.790, 104.850, 110.360, 112.740, 115.120, 117.500, 119.880,
	122.260, 124.640, 126.040, 123.960, 121.880, 119.790, 117.710, 115.620, 113.540, 111.460,
	109.050, 105.900, 102.740, 99.580, 96.430, 93.270, 90.110, 86.960, 83.900, 80.990,
	78.090, 75.180, 72.280, 69.380, 66.470, 63.570, 61.070, 59.050, 57.030, 55.010,
	53.190, 51.580, 49.960, 48.340, 46.730, 45.110, 43.490, 41.880, 40.260, 38.650,
	37.390, 36.380, 35.370, 34.360, 33.350, 32.340, 31.330, 30.320, 29.310, 28.300,
	27.290, 26.280, 25.450, 24.700, 23.940, 23.180, 22.420, 21.670, 20.910, 20.150,
	19.680, 19.270, 18.870, 18.460, 18.060, 17.660, 17.250, 16.850, 16.440, 16.040,
	15.730, 15.420, 15.120, 14.820, 14.520, 14.210, 13.910, 13.610, 13.300, 13.000,
}

// Ks_SupraleitenderZustand_W_mK  (superconducting state, curve 2; meets Kn at 4.646 K)
var pbLambdaSCTable = [pbDatasetPoints]float64{
	0.000, 0.100, 0.200, 0.300, 0.400, 0.520, 0.820, 1.120, 1.420, 1.730,
	2.050, 2.560, 3.060, 3.570, 4.070, 4.640, 5.550, 6.450, 7.360, 8.270,
	9.200, 10.210, 11.220, 12.230, 13.240, 14.300, 15.520, 16.730, 17.940, 19.150,
	20.610, 22.630, 24.650, 26.670, 28.690, 30.920, 33.550, 36.170, 38.800, 41.420,
	44.280, 47.480, 50.680, 53.880, 57.070, 60.270, 61.070, 59.050, 57.030, 55.010,
	53.190, 51.580, 49.960, 48.340, 46.730, 45.110, 43.490, 41.880, 40.260, 38.650,
	37.390, 36.380, 35.370, 34.360, 33.350, 32.340, 31.330, 30.320, 29.310, 28.300,
	27.290, 26.280, 25.450, 24.700, 23.940, 23.180, 22.420, 21.670, 20.910, 20.150,
	19.680, 19.270, 18.870, 18.460, 18.060, 17.660, 17.250, 16.850, 16.440, 16.040,
	15.730, 15.420, 15.120, 14.820, 14.520, 14.210, 13.910, 13.610, 13.300, 13.000,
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

// pbBuildSlopes computes shape-preserving node slopes on the NON-uniform knot
// grid pbDatasetT (weighted harmonic mean of the neighbouring secants, as in
// Fritsch & Carlson / scipy PchipInterpolator).  The interpolant is monotone
// between knots, so it can never overshoot the tabulated maximum or dip below
// zero.
func pbBuildSlopes(y *[pbDatasetPoints]float64) pbSlopes {
	var d pbSlopes
	const n = pbDatasetPoints
	var h, m [n - 1]float64
	for i := 0; i < n-1; i++ {
		h[i] = pbDatasetT[i+1] - pbDatasetT[i]
		m[i] = (y[i+1] - y[i]) / h[i]
	}
	for i := 1; i < n-1; i++ {
		if m[i-1]*m[i] <= 0 {
			d[i] = 0
			continue
		}
		w1 := 2*h[i] + h[i-1]
		w2 := h[i] + 2*h[i-1]
		d[i] = (w1 + w2) / (w1/m[i-1] + w2/m[i])
	}
	edge := func(h0, h1, m0, m1 float64) float64 {
		t := ((2*h0+h1)*m0 - h0*m1) / (h0 + h1)
		if pbSign(t) != pbSign(m0) {
			return 0
		}
		if pbSign(m0) != pbSign(m1) && math.Abs(t) > 3*math.Abs(m0) {
			return 3 * m0
		}
		return t
	}
	d[0] = edge(h[0], h[1], m[0], m[1])
	d[n-1] = edge(h[n-2], h[n-3], m[n-2], m[n-3])
	return d
}

// pbInterp evaluates a dataset column at temperature tK (clamped to 0 ... 10 K).
// At a knot the tabulated value is returned exactly.
func pbInterp(y *[pbDatasetPoints]float64, d *pbSlopes, tK float64) float64 {
	t := pbClamp(tK, pbDatasetT[0], pbDatasetT[pbDatasetPoints-1])
	// largest i with pbDatasetT[i] <= t
	i := sort.SearchFloat64s(pbDatasetT[:], t+pbEps) - 1
	if i < 0 {
		i = 0
	}
	if i >= pbDatasetPoints-1 {
		return y[pbDatasetPoints-1]
	}
	if math.Abs(t-pbDatasetT[i]) < pbEps {
		return y[i]
	}
	h := pbDatasetT[i+1] - pbDatasetT[i]
	s := (t - pbDatasetT[i]) / h
	s2, s3 := s*s, s*s*s
	h00 := 2*s3 - 3*s2 + 1
	h10 := s3 - 2*s2 + s
	h01 := -2*s3 + 3*s2
	h11 := s3 - s2
	return h00*y[i] + h10*h*d[i] + h01*y[i+1] + h11*h*d[i+1]
}

// Kn (normal state) and Ks (superconducting state) -- each uses ONLY its own column.
func pbLambdaSC(tK float64) float64 { return pbInterp(&pbLambdaSCTable, &pbSlopesSC, tK) }
func pbLambdaN(tK float64) float64  { return pbInterp(&pbLambdaNTable, &pbSlopesN, tK) }

// ---------------------------------------------------------------------------
//  Superconducting / normal state
// ---------------------------------------------------------------------------

func pbCriticalFieldOe(tK float64) float64 {
	if tK >= pbTransitionK {
		return 0
	}
	r := math.Max(0, tK) / pbTransitionK
	return hc0Oe * (1 - r*r)
}

// pbIsSuperconducting: superconducting only below the transition point AND with
// the applied field below Hc(T).  H = 0 -> SC for T < 4.646 K (curve 2);
// H = 300 Oe >= Hc(T) for every T -> normal over the whole range (curve 1).
// Above 4.646 K the Ks and Kn columns coincide, so the switch is continuous.
func pbIsSuperconducting(tK, fieldOe float64) bool {
	return tK < pbTransitionK && fieldOe < pbCriticalFieldOe(tK)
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
		le = ln * geilikmanKresinRatio(tK, pbTransitionK)
	}
	le = math.Min(le, total)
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

// pbIndexForT returns the index of the dataset knot nearest to tK.
func pbIndexForT(tK float64) int {
	i := sort.SearchFloat64s(pbDatasetT[:], tK)
	if i <= 0 {
		return 0
	}
	if i >= pbDatasetPoints {
		return pbDatasetPoints - 1
	}
	if tK-pbDatasetT[i-1] <= pbDatasetT[i]-tK {
		return i - 1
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
// setting) on the requested temperature grid -- default: the 100 CSV knots.
func (sim *ThermalSimulator) emitCurveData(cmd pbCommand) {
	xs := cmd.Temperatures
	if len(xs) == 0 {
		xs = append([]float64(nil), pbDatasetT[:]...)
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
