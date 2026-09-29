package simulator

import (
	"encoding/json"
	"math"
	"math/rand"
	"time"
)

const (
	pressureCmdSetPressure  = "SET_PRESSURE"
	pressureCmdSetTemp      = "SET_TEMPERATURE"
	pressureCmdStartSweep   = "START_SWEEP"
	pressureCmdStop         = "STOP"
	pressureCmdSelectSample = "SELECT_SAMPLE"
)

const (
	pressureMinKbar  = 0.0
	pressureMaxKbar  = 25.0
	pressureDTcDKbar = 0.55

	pressureNoiseFraction = 0.005
)

type PressureFrame struct {
	Phase              string  `json:"phase"`
	TimeS              float64 `json:"timeS"`
	PressureKbar       float64 `json:"pressureKbar"`
	TemperatureK       float64 `json:"temperatureK"`
	TargetTemperatureK float64 `json:"targetTemperatureK"`
	CriticalTempK      float64 `json:"criticalTempK"`
	RhoCMOhmCm         float64 `json:"rhoCMOhmCm"`
	Regime             string  `json:"regime"`
	IsSuperconducting  bool    `json:"isSuperconducting"`
}

type pressureCommand struct {
	PressureKbar float64 `json:"pressureKbar"`
	TargetTK     float64 `json:"targetTK"`
	FromK        float64 `json:"fromK"`
	ToK          float64 `json:"toK"`
	RateKmin     float64 `json:"rateKmin"`
	SampleIndex  int     `json:"sampleIndex"`
}

type PressureSimulator struct {
	baseSample Sample

	phase         string
	timeS         float64
	pressureKbar  float64
	temperatureK  float64
	targetTempK   float64
	sweepFromK    float64
	sweepToK      float64
	sweepRateKmin float64

	rng *rand.Rand
}

func NewPressureSimulator() LabSimulator {
	return &PressureSimulator{
		baseSample: Sample{
			ID: 0, X: 0.19,
			TcK: 60.0, AlphaStar: 0.0045, DeltaStarEV: 0.021,
		},
		phase:         PhaseIdle,
		temperatureK:  100,
		targetTempK:   100,
		sweepFromK:    150,
		sweepToK:      4.2,
		sweepRateKmin: 6.0,
		rng:           rand.New(rand.NewSource(time.Now().UnixNano())),
	}
}

func (sim *PressureSimulator) sampleAtPressure() Sample {
	s := sim.baseSample
	s.TcK = math.Max(0, s.TcK+pressureDTcDKbar*sim.pressureKbar)
	return s
}

func (sim *PressureSimulator) HandleMessage(msgType string, raw json.RawMessage) {
	var cmd pressureCommand
	payload := ExtractPayload(raw)
	if len(payload) > 0 {
		_ = json.Unmarshal(payload, &cmd)
	}

	switch NormalizeCmdType(msgType) {
	case pressureCmdSetPressure:
		sim.phase = PhaseManual
		sim.pressureKbar = clamp(cmd.PressureKbar, pressureMinKbar, pressureMaxKbar)

	case pressureCmdSetTemp:
		sim.phase = PhaseManual
		sim.targetTempK = clamp(cmd.TargetTK, sampleMinK, sampleMaxK)
		sim.temperatureK = sim.targetTempK

	case pressureCmdStartSweep:
		sim.sweepFromK = clamp(cmd.FromK, sampleMinK, sampleMaxK)
		sim.sweepToK = clamp(cmd.ToK, sampleMinK, sampleMaxK)
		sim.sweepRateKmin = math.Max(0.1, cmd.RateKmin)
		sim.temperatureK = sim.sweepFromK
		sim.targetTempK = sim.sweepToK
		sim.timeS = 0
		sim.phase = PhaseSweeping

	case pressureCmdStop:
		sim.phase = PhaseIdle
		sim.targetTempK = sim.temperatureK

	case pressureCmdSelectSample:

	}
}

func (sim *PressureSimulator) Tick(dt float64) (any, bool) {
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

	sample := sim.sampleAtPressure()
	rho, regime, isSC := computeRhoC(sample, sim.temperatureK)

	noise := 1 + (sim.rng.Float64()*2-1)*pressureNoiseFraction
	rhoNoisy := rho * noise
	if isSC {
		rhoNoisy = 0
	}

	frame := PressureFrame{
		Phase:              sim.phase,
		TimeS:              sim.timeS,
		PressureKbar:       sim.pressureKbar,
		TemperatureK:       sim.temperatureK,
		TargetTemperatureK: sim.targetTempK,
		CriticalTempK:      sample.TcK,
		RhoCMOhmCm:         rhoNoisy,
		Regime:             string(regime),
		IsSuperconducting:  isSC,
	}
	return frame, true
}
