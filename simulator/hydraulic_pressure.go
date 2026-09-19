// Package simulator implements the c-axis transport physics for
// Y(1-x)Pr(x)Ba2Cu3O7-d single crystals: the resistive superconducting
// transition, the pseudogap-corrected thermal-activation law, and Mott 3D
// variable-range hopping for the heavily-doped, localized samples.
package simulator

import (
	"encoding/json"
	"math"
	"math/rand"
	"time"
)

const (
	kBeVPerK          = 8.617e-5 // Boltzmann constant, eV/K
	mottRho0Prefactor = 0.015    // mOhm*cm * K^-0.5, shared by all VRH samples
	noiseFraction     = 0.005    // +/- 0.5% simulated measurement noise
	tickHz            = 60
	sampleMinK        = 4.2
	sampleMaxK        = 300.0
)

// ── Regimes ────────────────────────────────────────────────────────────

type Regime string

const (
	RegimeSC         Regime = "SC"
	RegimeTransition Regime = "TRANSITION"
	RegimeVRH        Regime = "VRH"
	RegimePseudogap  Regime = "PSEUDOGAP"
)

// ── Phases (mirrors frontend constants.js PHASE) ─────────────────────────

const (
	PhaseIdle     = "IDLE"
	PhaseManual   = "MANUAL"
	PhaseSweeping = "SWEEPING"
)

// ── Sample table ──────────────────────────────────────────────────────────

// Sample holds the fixed physical parameters for one Y(1-x)Pr(x)Ba2Cu3O7-d
// crystal. TcK decreases with x, reaching full suppression at x=0.50.
// AlphaStar/DeltaStarEV parameterize the pseudogap-corrected activation law;
// HasVRH samples (x >= 0.34) additionally show Mott 3D VRH localization
// below TCrossK, with T0K solved so the two curves meet continuously there.
type Sample struct {
	ID          int
	X           float64
	TcK         float64
	AlphaStar   float64
	DeltaStarEV float64
	HasVRH      bool
	TCrossK     float64
	Rho0Mott    float64
	T0K         float64
}

func buildSamples() []Sample {
	raw := []Sample{
		{ID: 1, X: 0.00, TcK: 91.0, AlphaStar: 0.0028, DeltaStarEV: 0.0095, HasVRH: false},
		{ID: 2, X: 0.05, TcK: 85.0, AlphaStar: 0.0031, DeltaStarEV: 0.0125, HasVRH: false},
		{ID: 3, X: 0.19, TcK: 60.0, AlphaStar: 0.0045, DeltaStarEV: 0.021, HasVRH: false},
		{ID: 4, X: 0.23, TcK: 50.0, AlphaStar: 0.0052, DeltaStarEV: 0.026, HasVRH: false},
		{ID: 5, X: 0.34, TcK: 25.0, AlphaStar: 0.0075, DeltaStarEV: 0.038, HasVRH: true, TCrossK: 70},
		{ID: 6, X: 0.43, TcK: 10.0, AlphaStar: 0.010, DeltaStarEV: 0.052, HasVRH: true, TCrossK: 95},
		{ID: 7, X: 0.48, TcK: 3.0, AlphaStar: 0.012, DeltaStarEV: 0.061, HasVRH: true, TCrossK: 120},
		{ID: 8, X: 0.50, TcK: 0.0, AlphaStar: 0.014, DeltaStarEV: 0.068, HasVRH: true, TCrossK: 150},
	}
	samples := make([]Sample, len(raw))
	for i, s := range raw {
		s.Rho0Mott = mottRho0Prefactor
		if s.HasVRH {
			s.T0K = solveMottT0K(s.TCrossK, s.AlphaStar, s.DeltaStarEV, s.Rho0Mott)
		}
		samples[i] = s
	}
	return samples
}

// ── Physics ───────────────────────────────────────────────────────────────

// pseudogapRhoMOhmCm: rho_c(T) = alphaStar * T * exp(deltaStarEV / (kB*T))
func pseudogapRhoMOhmCm(tK, alphaStar, deltaStarEV float64) float64 {
	if tK <= 0 {
		return math.Inf(1)
	}
	return alphaStar * tK * math.Exp(deltaStarEV/(kBeVPerK*tK))
}

// mottRhoMOhmCm: rho(T) = rho0 * T^0.5 * exp[(T0/T)^0.25]  (Mott 3D VRH)
func mottRhoMOhmCm(tK, rho0Mott, t0K float64) float64 {
	if tK <= 0 {
		return math.Inf(1)
	}
	return rho0Mott * math.Sqrt(tK) * math.Exp(math.Pow(t0K/tK, 0.25))
}

// solveMottT0K picks T0 so the VRH curve meets the pseudogap curve exactly
// at the crossover temperature (continuous rho_c(T)).
func solveMottT0K(tCrossK, alphaStar, deltaStarEV, rho0Mott float64) float64 {
	rhoAtCross := pseudogapRhoMOhmCm(tCrossK, alphaStar, deltaStarEV)
	ratio := rhoAtCross / (rho0Mott * math.Sqrt(tCrossK))
	l := math.Log(ratio)
	if l < 0.05 {
		l = 0.05 // guard against a non-physical (<=0) logarithm
	}
	return tCrossK * math.Pow(l, 4)
}

// transitionWidthK: the resistive transition broadens with Pr disorder.
func transitionWidthK(x float64) float64 {
	return 0.5 + 4.0*x
}

func normalStateRho(s Sample, t float64) float64 {
	if s.HasVRH && t < s.TCrossK {
		return mottRhoMOhmCm(t, s.Rho0Mott, s.T0K)
	}
	return pseudogapRhoMOhmCm(t, s.AlphaStar, s.DeltaStarEV)
}

func regimeAt(s Sample, t float64) Regime {
	if s.HasVRH && t < s.TCrossK {
		return RegimeVRH
	}
	return RegimePseudogap
}

// computeRhoC returns (rho_c in mOhm*cm, regime, isSuperconducting) for a
// sample at temperature t, unifying the SC transition, VRH localization, and
// pseudogap-activated regimes into one continuous curve.
func computeRhoC(s Sample, t float64) (float64, Regime, bool) {
	return computeRhoCWithExtraWidth(s, t, 0)
}

// computeRhoCWithExtraWidth is computeRhoC generalized with an additive
// transition-broadening term (in K), so other labs can model physical
// effects that widen the resistive transition without duplicating the
// SC/transition/normal-state branching (e.g. vortex-fluctuation
// broadening in an applied magnetic field).
func computeRhoCWithExtraWidth(s Sample, t float64, extraWidthK float64) (float64, Regime, bool) {
	if s.TcK > 0 {
		width := transitionWidthK(s.X) + math.Max(0, extraWidthK)
		if t <= s.TcK {
			return 0, RegimeSC, true
		}
		if t < s.TcK+width {
			normal := normalStateRho(s, t)
			f := (t - s.TcK) / width
			smooth := f * f * (3 - 2*f)
			return normal * smooth, RegimeTransition, false
		}
	}
	return normalStateRho(s, t), regimeAt(s, t), false
}

// ── Commands (wire format from the frontend) ─────────────────────────────

type Command struct {
	Type        string  `json:"type"`
	SampleIndex int     `json:"sampleIndex"`
	TargetTK    float64 `json:"targetTK"`
	FromK       float64 `json:"fromK"`
	ToK         float64 `json:"toK"`
	RateKmin    float64 `json:"rateKmin"`
}

const (
	CmdSelectSample   = "CMD_SELECT_SAMPLE"
	CmdSetTemperature = "CMD_SET_TEMPERATURE"
	CmdStartSweep     = "CMD_START_SWEEP"
	CmdStop           = "CMD_STOP"
)

// ── Telemetry frame (wire format to the frontend) ────────────────────────

type Frame struct {
	Phase              string   `json:"phase"`
	TimeS              float64  `json:"timeS"`
	SampleIndex        int      `json:"sampleIndex"`
	X                  float64  `json:"x"`
	TemperatureK       float64  `json:"temperatureK"`
	TargetTemperatureK float64  `json:"targetTemperatureK"`
	CriticalTempK      float64  `json:"criticalTempK"`
	RhoCMOhmCm         float64  `json:"rhoCMOhmCm"`
	ReciprocalTK       float64  `json:"reciprocalTK"`
	InvT4              float64  `json:"invT4"`
	LnRhoC             *float64 `json:"lnRhoC"`
	LnRhoCOverT        *float64 `json:"lnRhoCOverT"`
	LnRhoCOverSqrtT    *float64 `json:"lnRhoCOverSqrtT"`
	Regime             string   `json:"regime"`
	IsSuperconducting  bool     `json:"isSuperconducting"`
	BiasCurrentMA      float64  `json:"biasCurrentMA"`
	NanovoltmeterUV    float64  `json:"nanovoltmeterUV"`
	HeaterPercent      float64  `json:"heaterPercent"`
}

// ── Simulator: one instance drives one connected client at 60 Hz ─────────

type Simulator struct {
	samples       []Sample
	sampleIndex   int
	phase         string
	temperatureK  float64
	targetTempK   float64
	sweepFromK    float64
	sweepToK      float64
	sweepRateKmin float64
	timeS         float64
	rng           *rand.Rand
}

func NewSimulator() *Simulator {
	return &Simulator{
		samples:       buildSamples(),
		sampleIndex:   1,
		phase:         PhaseIdle,
		temperatureK:  300,
		targetTempK:   300,
		sweepFromK:    300,
		sweepToK:      4.2,
		sweepRateKmin: 6.0,
		rng:           rand.New(rand.NewSource(time.Now().UnixNano())),
	}
}

func (sim *Simulator) currentSample() Sample {
	for _, s := range sim.samples {
		if s.ID == sim.sampleIndex {
			return s
		}
	}
	return sim.samples[0]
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

// HandleCommand mutates simulator state in response to a frontend command.
func (sim *Simulator) HandleCommand(cmd Command) {
	switch NormalizeCmdType(cmd.Type) {
	case NormalizeCmdType(CmdSelectSample):
		if cmd.SampleIndex >= 1 && cmd.SampleIndex <= len(sim.samples) {
			sim.sampleIndex = cmd.SampleIndex
		}
	case NormalizeCmdType(CmdSetTemperature):
		sim.phase = PhaseManual
		sim.targetTempK = clamp(cmd.TargetTK, sampleMinK, sampleMaxK)
		sim.temperatureK = sim.targetTempK
	case NormalizeCmdType(CmdStartSweep):
		if cmd.SampleIndex >= 1 && cmd.SampleIndex <= len(sim.samples) {
			sim.sampleIndex = cmd.SampleIndex
		}
		sim.sweepFromK = clamp(cmd.FromK, sampleMinK, sampleMaxK)
		sim.sweepToK = clamp(cmd.ToK, sampleMinK, sampleMaxK)
		sim.sweepRateKmin = math.Max(0.1, cmd.RateKmin)
		sim.temperatureK = sim.sweepFromK
		sim.targetTempK = sim.sweepToK
		sim.timeS = 0
		sim.phase = PhaseSweeping
	case NormalizeCmdType(CmdStop):
		sim.phase = PhaseIdle
		sim.targetTempK = sim.temperatureK
	}
}

// HandleMessage adapts the generic LabSimulator wire contract to
// HandleCommand: it pulls the command payload out of whichever schema the
// client used (see ExtractPayload) and decodes it into a Command, using
// msgType (the envelope's top-level "type") as the authoritative command
// type even when the nested payload doesn't repeat it.
func (sim *Simulator) HandleMessage(msgType string, raw json.RawMessage) {
	var cmd Command
	payload := ExtractPayload(raw)
	if len(payload) > 0 {
		_ = json.Unmarshal(payload, &cmd) // malformed payload -> zero-value fields, safely ignored below
	}
	cmd.Type = msgType
	sim.HandleCommand(cmd)
}

// Tick satisfies LabSimulator by wrapping the sample-physics tick below.
// YPrBCO frames are sent flat (no envelope) every server frame, matching
// the frontend hook's `if (frame.phase) applyServerFrame(frame)` check.
func (sim *Simulator) Tick(dt float64) (any, bool) {
	return sim.tickFrame(dt), true
}

// NewYPrBCOSimulator constructs a fresh, isolated YPrBCO transport lab
// engine for a single connection.
func NewYPrBCOSimulator() LabSimulator {
	return NewSimulator()
}

// tickFrame advances the sweep (if active) by dt seconds and computes the
// next telemetry frame at the sample's current temperature, at simulated
// 60 Hz.
func (sim *Simulator) tickFrame(dt float64) Frame {
	if sim.phase == PhaseSweeping {
		ratePerSec := sim.sweepRateKmin / 60.0
		direction := 1.0
		if sim.sweepToK < sim.temperatureK {
			direction = -1.0
		}
		sim.temperatureK += direction * ratePerSec * dt
		sim.timeS += dt

		reached := (direction > 0 && sim.temperatureK >= sim.sweepToK) || (direction < 0 && sim.temperatureK <= sim.sweepToK)
		if reached {
			sim.temperatureK = sim.sweepToK
			sim.phase = PhaseIdle
			sim.targetTempK = sim.temperatureK
		}
	} else {
		sim.timeS += dt
	}

	sample := sim.currentSample()
	rho, regime, isSC := computeRhoC(sample, sim.temperatureK)

	noise := 1 + (sim.rng.Float64()*2-1)*noiseFraction
	rhoNoisy := rho * noise
	if isSC {
		rhoNoisy = 0
	}

	invT := 1.0 / sim.temperatureK
	invT4 := math.Pow(invT, 0.25)

	var lnRho, lnRhoOverT, lnRhoOverSqrtT *float64
	if rhoNoisy > 0 {
		v1 := math.Log(rhoNoisy)
		v2 := math.Log(rhoNoisy / sim.temperatureK)
		v3 := math.Log(rhoNoisy / math.Sqrt(sim.temperatureK))
		lnRho, lnRhoOverT, lnRhoOverSqrtT = &v1, &v2, &v3
	}

	heaterPercent := 0.0
	if sim.phase == PhaseSweeping && sim.sweepToK > sim.temperatureK {
		heaterPercent = math.Min(100, sim.sweepRateKmin*8)
	}

	biasCurrentMA := 1.0
	// Representative c-axis geometry for the nanovoltmeter readout:
	// V = I * R, R = rho_c * thickness / area.
	const thicknessCm = 0.002 // ~20 micron effective c-axis path length
	const areaCm2 = 0.01      // ~1 mm x 1 mm contact area
	rOhm := (rhoNoisy / 1000.0) * thicknessCm / areaCm2
	nanovoltUV := rOhm * (biasCurrentMA / 1000.0) * 1e6

	return Frame{
		Phase:              sim.phase,
		TimeS:              sim.timeS,
		SampleIndex:        sample.ID,
		X:                  sample.X,
		TemperatureK:       sim.temperatureK,
		TargetTemperatureK: sim.targetTempK,
		CriticalTempK:      sample.TcK,
		RhoCMOhmCm:         rhoNoisy,
		ReciprocalTK:       invT,
		InvT4:              invT4,
		LnRhoC:             lnRho,
		LnRhoCOverT:        lnRhoOverT,
		LnRhoCOverSqrtT:    lnRhoOverSqrtT,
		Regime:             string(regime),
		IsSuperconducting:  isSC,
		BiasCurrentMA:      biasCurrentMA,
		NanovoltmeterUV:    nanovoltUV,
		HeaterPercent:      heaterPercent,
	}
}