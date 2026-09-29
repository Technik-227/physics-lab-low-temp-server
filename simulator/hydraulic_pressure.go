package simulator

import (
	"encoding/json"
	"math"
	"math/rand"
	"time"
)

const (
	kBeVPerK          = 8.617e-5
	mottRho0Prefactor = 0.015
	noiseFraction     = 0.005
	tickHz            = 60
	sampleMinK        = 4.2
	sampleMaxK        = 300.0
)

type Regime string

const (
	RegimeSC         Regime = "SC"
	RegimeTransition Regime = "TRANSITION"
	RegimeVRH        Regime = "VRH"
	RegimePseudogap  Regime = "PSEUDOGAP"
)

const (
	PhaseIdle     = "IDLE"
	PhaseManual   = "MANUAL"
	PhaseSweeping = "SWEEPING"
)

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

func pseudogapRhoMOhmCm(tK, alphaStar, deltaStarEV float64) float64 {
	if tK <= 0 {
		return math.Inf(1)
	}
	return alphaStar * tK * math.Exp(deltaStarEV/(kBeVPerK*tK))
}

func mottRhoMOhmCm(tK, rho0Mott, t0K float64) float64 {
	if tK <= 0 {
		return math.Inf(1)
	}
	return rho0Mott * math.Sqrt(tK) * math.Exp(math.Pow(t0K/tK, 0.25))
}

func solveMottT0K(tCrossK, alphaStar, deltaStarEV, rho0Mott float64) float64 {
	rhoAtCross := pseudogapRhoMOhmCm(tCrossK, alphaStar, deltaStarEV)
	ratio := rhoAtCross / (rho0Mott * math.Sqrt(tCrossK))
	l := math.Log(ratio)
	if l < 0.05 {
		l = 0.05
	}
	return tCrossK * math.Pow(l, 4)
}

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

func computeRhoC(s Sample, t float64) (float64, Regime, bool) {
	return computeRhoCWithExtraWidth(s, t, 0)
}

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

func (sim *Simulator) HandleMessage(msgType string, raw json.RawMessage) {
	var cmd Command
	payload := ExtractPayload(raw)
	if len(payload) > 0 {
		_ = json.Unmarshal(payload, &cmd)
	}
	cmd.Type = msgType
	sim.HandleCommand(cmd)
}

func (sim *Simulator) Tick(dt float64) (any, bool) {
	return sim.tickFrame(dt), true
}

func NewYPrBCOSimulator() LabSimulator {
	return NewSimulator()
}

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
	const thicknessCm = 0.002
	const areaCm2 = 0.01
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
