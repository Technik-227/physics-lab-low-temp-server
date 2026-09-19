package simulator

import (
	"encoding/json"
	"math"
	"math/rand"
	"time"
)

// Fluctuation Lab measures the Aslamasov-Larkin paraconductivity: excess
// conductivity from short-lived superconducting fluctuations that appears
// just above Tc, before thermal activation takes over deeper into the
// normal state. It reuses the same Sample table and normal-state physics
// as the YPrBCO lab (buildSamples, computeRhoC) so both labs describe a
// consistent underlying material.
//
// Command type strings are assumed to be SELECT_SAMPLE, SET_TEMPERATURE,
// START_SWEEP, STOP (optionally "CMD_"-prefixed).
const (
	fluctCmdSelectSample = "SELECT_SAMPLE"
	fluctCmdSetTemp      = "SET_TEMPERATURE"
	fluctCmdStartSweep   = "START_SWEEP"
	fluctCmdStop         = "STOP"
)

// RegimeFluctuation marks the temperature window just above Tc where
// Aslamasov-Larkin fluctuations measurably enhance conductivity, before
// the sample settles into ordinary VRH/pseudogap normal-state behavior.
const RegimeFluctuation Regime = "FLUCTUATION"

const (
	// flAmplitudeMOhmCmInv is the AL paraconductivity amplitude, in
	// (mOhm*cm)^-1; tuned to be a visible but not dominant correction
	// near Tc for the resistivity scale used throughout this package.
	flAmplitudeMOhmCmInv = 0.015

	// flWindowMultiplier bounds how far above Tc+width the fluctuation
	// correction is evaluated; it decays as 1/epsilon regardless, but
	// this avoids computing it deep in the normal state where it is
	// negligible anyway.
	flWindowMultiplier = 1.5

	fluctNoiseFraction = 0.005
)

// FluctuationFrame is the flat telemetry frame for /ws/fluctuation.
type FluctuationFrame struct {
	Phase                          string  `json:"phase"`
	TimeS                          float64 `json:"timeS"`
	SampleIndex                    int     `json:"sampleIndex"`
	X                              float64 `json:"x"`
	TemperatureK                   float64 `json:"temperatureK"`
	TargetTemperatureK             float64 `json:"targetTemperatureK"`
	CriticalTempK                  float64 `json:"criticalTempK"`
	RhoCMOhmCm                     float64 `json:"rhoCMOhmCm"`
	FluctuationConductivityInvMOhm float64 `json:"fluctuationConductivityInvMOhmCm"`
	Regime                         string  `json:"regime"`
	IsSuperconducting              bool    `json:"isSuperconducting"`
}

type fluctuationCommand struct {
	SampleIndex int     `json:"sampleIndex"`
	SampleID    int     `json:"sampleId"` // the frontend hook's selectSample(sampleId) param name
	TargetTK    float64 `json:"targetTK"`
	FromK       float64 `json:"fromK"`
	ToK         float64 `json:"toK"`
	RateKmin    float64 `json:"rateKmin"`
}

// FluctuationSimulator is the per-connection engine backing
// /ws/fluctuation.
type FluctuationSimulator struct {
	samples       []Sample
	sampleIndex   int
	phase         string
	timeS         float64
	temperatureK  float64
	targetTempK   float64
	sweepFromK    float64
	sweepToK      float64
	sweepRateKmin float64

	rng *rand.Rand
}

// NewFluctuationSimulator constructs a fresh, isolated Fluctuation Lab
// engine for a single connection.
func NewFluctuationSimulator() LabSimulator {
	return &FluctuationSimulator{
		samples:       buildSamples(),
		sampleIndex:   1,
		phase:         PhaseIdle,
		temperatureK:  100,
		targetTempK:   100,
		sweepFromK:    150,
		sweepToK:      4.2,
		sweepRateKmin: 6.0,
		rng:           rand.New(rand.NewSource(time.Now().UnixNano())),
	}
}

func (sim *FluctuationSimulator) currentSample() Sample {
	for _, s := range sim.samples {
		if s.ID == sim.sampleIndex {
			return s
		}
	}
	return sim.samples[0]
}

// HandleMessage implements LabSimulator.
func (sim *FluctuationSimulator) HandleMessage(msgType string, raw json.RawMessage) {
	var cmd fluctuationCommand
	payload := ExtractPayload(raw)
	if len(payload) > 0 {
		_ = json.Unmarshal(payload, &cmd)
	}

	switch NormalizeCmdType(msgType) {
	case fluctCmdSelectSample:
		idx := cmd.SampleIndex
		if idx == 0 {
			idx = cmd.SampleID
		}
		if idx >= 1 && idx <= len(sim.samples) {
			sim.sampleIndex = idx
		}

	case fluctCmdSetTemp:
		sim.phase = PhaseManual
		sim.targetTempK = clamp(cmd.TargetTK, sampleMinK, sampleMaxK)
		sim.temperatureK = sim.targetTempK

	case fluctCmdStartSweep:
		sim.sweepFromK = clamp(cmd.FromK, sampleMinK, sampleMaxK)
		sim.sweepToK = clamp(cmd.ToK, sampleMinK, sampleMaxK)
		sim.sweepRateKmin = math.Max(0.1, cmd.RateKmin)
		sim.temperatureK = sim.sweepFromK
		sim.targetTempK = sim.sweepToK
		sim.timeS = 0
		sim.phase = PhaseSweeping

	case fluctCmdStop:
		sim.phase = PhaseIdle
		sim.targetTempK = sim.temperatureK
	}
}

// fluctuationConductivityInvMOhmCm returns the Aslamasov-Larkin excess
// conductivity (in (mOhm*cm)^-1) at temperature t above critical
// temperature tc, using a reduced-temperature epsilon = (T-Tc)/Tc form
// that grows as T -> Tc+ and decays quickly away from it. epsilon is
// floored to keep the result finite arbitrarily close to Tc.
func fluctuationConductivityInvMOhmCm(t, tc float64) float64 {
	if tc <= 0 || t <= tc {
		return 0
	}
	const epsilonFloor = 5e-3
	epsilon := (t - tc) / tc
	if epsilon < epsilonFloor {
		epsilon = epsilonFloor
	}
	return flAmplitudeMOhmCmInv / epsilon
}

// Tick implements LabSimulator.
func (sim *FluctuationSimulator) Tick(dt float64) (any, bool) {
	if sim.phase == PhaseSweeping {
		ratePerSec := sim.sweepRateKmin / 60.0
		direction := 1.0
		if sim.sweepToK < sim.temperatureK {
			direction = -1.0
		}
		sim.temperatureK += direction * ratePerSec * dt
		sim.timeS += dt

		reached := (direction > 0 && sim.temperatureK >= sim.sweepToK) ||
			(direction < 0 && sim.temperatureK <= sim.sweepToK)
		if reached {
			sim.temperatureK = sim.sweepToK
			sim.phase = PhaseIdle
			sim.targetTempK = sim.temperatureK
		}
	} else {
		sim.timeS += dt
	}

	sample := sim.currentSample()
	baseRho, regime, isSC := computeRhoC(sample, sim.temperatureK)

	flSigma := 0.0
	rho := baseRho
	if !isSC && sample.TcK > 0 {
		width := transitionWidthK(sample.X)
		upperEdge := sample.TcK + width*flWindowMultiplier
		if sim.temperatureK < upperEdge {
			flSigma = fluctuationConductivityInvMOhmCm(sim.temperatureK, sample.TcK)
			if flSigma > 0 && baseRho > 0 {
				sigmaN := 1.0 / baseRho
				rho = 1.0 / (sigmaN + flSigma)
				regime = RegimeFluctuation
			}
		}
	}

	noise := 1 + (sim.rng.Float64()*2-1)*fluctNoiseFraction
	rhoNoisy := rho * noise
	if isSC {
		rhoNoisy = 0
	}

	frame := FluctuationFrame{
		Phase:                          sim.phase,
		TimeS:                          sim.timeS,
		SampleIndex:                    sample.ID,
		X:                              sample.X,
		TemperatureK:                   sim.temperatureK,
		TargetTemperatureK:             sim.targetTempK,
		CriticalTempK:                  sample.TcK,
		RhoCMOhmCm:                     rhoNoisy,
		FluctuationConductivityInvMOhm: flSigma,
		Regime:                         string(regime),
		IsSuperconducting:              isSC,
	}
	return frame, true
}