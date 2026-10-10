package simulator

import (
	"encoding/json"
	"math"
	"math/rand"
	"sync"
	"time"
)

const (
	schCmdSetUnitMode = "CMD_SET_UNIT_MODE"
	schCmdSetCurrent  = "CMD_SET_CURRENT"
	schCmdStartSweep  = "CMD_START_SWEEP"
	schCmdStep        = "CMD_STEP"
	schCmdStop        = "CMD_STOP"
	schCmdReset       = "CMD_RESET"
)

const (
	schModeContinuous = "continuous"
	schModeDiscrete   = "discrete"
)

type SchubnikovPhase string

const (
	schPhaseIdle      SchubnikovPhase = "IDLE"
	schPhaseLowering  SchubnikovPhase = "LOWERING_SAMPLE"
	schPhaseMeasuring SchubnikovPhase = "MEASURING"
	schPhaseCompleted SchubnikovPhase = "COMPLETED"
)

const (
	schUnitMOhmCm = "mOhm_cm"
	schUnitUOhmCm = "uOhm_cm"
)

const (
	schTMinK      = 0.0
	schTMaxK      = 300.0
	schGridPoints = 101
	schGridStepK  = (schTMaxK - schTMinK) / (schGridPoints - 1) // 3 K

	schLowerDurationS = 6.0

	schSampleCurrentMA     = 10.0
	schProbeSpacingCm      = 0.34
	schCrossSectionCm2     = 0.6 * 0.4
	schGeometryFactorPerCm = schProbeSpacingCm / schCrossSectionCm2

	schZeroSwitch = 1e-3

	schSolenoidOePerAmp = 1330.0
	schMaxFieldKOe      = 15.0
	schMaxSolenoidA     = schMaxFieldKOe * 1000 / schSolenoidOePerAmp

	schMaxStartK   = 250.0
	schMinRate     = 1.0
	schMaxRate     = 30.0
	schDefaultRate = 10.0

	schNoiseRelSigma  = 1e-3
	schNoiseAbsSigmaV = 2e-8

	schGridNodeEps = 1e-9
)

type SchubnikovCommand struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
	Seq     int64           `json:"seq"`
}

type SchubnikovEnvelope struct {
	Type    string `json:"type"`
	Payload any    `json:"payload"`
}

type SchubnikovStartPayload struct {
	UnitMode         string  `json:"unitMode"`
	StartK           float64 `json:"startK"`
	RateKPerS        float64 `json:"rateKPerS"`
	Mode             string  `json:"mode"`
	SolenoidCurrentA float64 `json:"solenoidCurrentA"`
}

type SchubnikovFrame struct {
	Phase             SchubnikovPhase `json:"phase"`
	UnitMode          string          `json:"unitMode"`
	Timestamp         float64         `json:"timestamp"`
	LowerProgress     float64         `json:"lowerProgress"`
	TemperatureK      float64         `json:"temperatureK"`
	Rho               float64         `json:"rho"`
	VoltageUxV        float64         `json:"voltageUxV"`
	CurrentMA         float64         `json:"currentMA"`
	IsSuperconducting bool            `json:"isSuperconducting"`
	SolenoidCurrentA  float64         `json:"solenoidCurrentA"`
	Ack               int64           `json:"ack"`
}

func schSigmoid(x float64) float64 { return 1 / (1 + math.Exp(-x)) }

func schRho1(t float64) float64 {
	s := schSigmoid((t - 22) / 2.0)
	if s < schZeroSwitch {
		return 0
	}
	return s * (45.44 + 17750/(t+1))
}

func schRho2(t float64) float64 {
	s := schSigmoid((t - 20) / 1.5)
	if s < schZeroSwitch {
		return 0
	}
	return s * (530 + 0.733*t + 135*math.Exp(-(t-25)/18))
}

func schRhoModel(unit string, t float64) float64 {
	t = math.Max(schTMinK, math.Min(schTMaxK, t))
	if unit == schUnitUOhmCm {
		return schRho2(t)
	}
	return schRho1(t)
}

func schTcOf(unit string) float64 {
	if unit == schUnitUOhmCm {
		return 20
	}
	return 22
}

func schToOhmCm(unit string) float64 {
	if unit == schUnitUOhmCm {
		return 1e-6
	}
	return 1e-3
}

func schValidUnit(u string) bool { return u == schUnitMOhmCm || u == schUnitUOhmCm }

var schDatasets = map[string][]float64{}

func init() {
	for _, u := range []string{schUnitMOhmCm, schUnitUOhmCm} {
		g := make([]float64, schGridPoints)
		for i := range g {
			g[i] = schRhoModel(u, float64(i)*schGridStepK)
		}
		schDatasets[u] = g
	}
}

func schRhoAt(unit string, t float64) float64 {
	idx := int(math.Round(t / schGridStepK))
	if idx >= 0 && idx < schGridPoints && math.Abs(float64(idx)*schGridStepK-t) < schGridNodeEps {
		if g, ok := schDatasets[unit]; ok {
			return g[idx]
		}
	}
	return schRhoModel(unit, t)
}

func schVoltageFromRho(unit string, rhoNative, currentMA float64) float64 {
	return (currentMA * 1e-3) * (rhoNative * schToOhmCm(unit)) * schGeometryFactorPerCm
}

type SchubnikovSession struct {
	mu    sync.Mutex
	rng   *rand.Rand
	noisy bool

	phase     SchubnikovPhase
	unit      string
	discrete  bool
	startK    float64
	rate      float64
	solenoidA float64

	tempK    float64
	lowerT   float64
	progress float64
	elapsed  float64

	ack   int64
	dirty bool
}

func NewSchubnikovSession() *SchubnikovSession {
	return &SchubnikovSession{
		rng:   rand.New(rand.NewSource(time.Now().UnixNano())),
		noisy: true,
		phase: schPhaseIdle,
		unit:  schUnitMOhmCm,
		rate:  schDefaultRate,
		dirty: true,
	}
}

func (s *SchubnikovSession) resetLocked() {
	s.phase = schPhaseIdle
	s.tempK = s.startK
	s.lowerT, s.progress, s.elapsed = 0, 0, 0
}

func (s *SchubnikovSession) Apply(c SchubnikovCommand) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if c.Seq > s.ack {
		s.ack = c.Seq
	}
	s.dirty = true

	switch c.Type {
	case schCmdSetUnitMode:
		var p struct {
			UnitMode string `json:"unitMode"`
		}
		if json.Unmarshal(c.Payload, &p) == nil && schValidUnit(p.UnitMode) &&
			(s.phase == schPhaseIdle || s.phase == schPhaseCompleted) {
			s.unit = p.UnitMode
			s.resetLocked()
		}

	case schCmdSetCurrent:
		var p struct {
			CurrentA float64 `json:"currentA"`
		}
		if json.Unmarshal(c.Payload, &p) == nil {
			s.solenoidA = clamp(p.CurrentA, 0, schMaxSolenoidA)
		}

	case schCmdStartSweep:
		var p SchubnikovStartPayload
		if s.phase != schPhaseIdle || json.Unmarshal(c.Payload, &p) != nil {
			return
		}
		if schValidUnit(p.UnitMode) {
			s.unit = p.UnitMode
		}
		s.startK = clamp(p.StartK, 0, schMaxStartK)
		s.rate = clamp(p.RateKPerS, schMinRate, schMaxRate)
		s.discrete = p.Mode == schModeDiscrete
		s.solenoidA = clamp(p.SolenoidCurrentA, 0, schMaxSolenoidA)
		s.resetLocked()
		s.phase = schPhaseLowering

	case schCmdStep:
		s.advanceDiscreteLocked()

	case schCmdStop, schCmdReset:
		s.resetLocked()
	}
}

func (s *SchubnikovSession) advanceDiscreteLocked() {
	if s.phase != schPhaseMeasuring || !s.discrete {
		return
	}
	next := (math.Floor(s.tempK/schGridStepK+schGridNodeEps) + 1) * schGridStepK
	s.tempK = math.Min(schTMaxK, next)
	if s.tempK >= schTMaxK {
		s.phase = schPhaseCompleted
	}
}

func (s *SchubnikovSession) advanceLocked(dt float64) bool {
	switch {
	case s.phase == schPhaseLowering:
		s.elapsed += dt
		s.lowerT += dt
		s.progress = math.Min(1, s.lowerT/schLowerDurationS)
		if s.progress >= 1 {
			s.phase = schPhaseMeasuring
			s.tempK = s.startK
		}
		return true

	case s.phase == schPhaseMeasuring && !s.discrete:
		s.elapsed += dt
		s.tempK = math.Min(schTMaxK, s.tempK+s.rate*dt)
		if s.tempK >= schTMaxK {
			s.phase = schPhaseCompleted
		}
		return true
	}
	return false
}

func (s *SchubnikovSession) Tick(dt float64) (SchubnikovFrame, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	moved := s.advanceLocked(dt)
	if !moved && !s.dirty {
		return SchubnikovFrame{}, false
	}
	s.dirty = false
	return s.frameLocked(), true
}

func (s *SchubnikovSession) Snapshot() SchubnikovFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.frameLocked()
}

func (s *SchubnikovSession) gauss() float64 {
	if !s.noisy {
		return 0
	}
	return s.rng.NormFloat64()
}

func (s *SchubnikovSession) frameLocked() SchubnikovFrame {
	live := s.phase == schPhaseMeasuring || s.phase == schPhaseCompleted
	f := SchubnikovFrame{
		Phase:             s.phase,
		UnitMode:          s.unit,
		Timestamp:         s.elapsed,
		LowerProgress:     s.progress,
		TemperatureK:      s.tempK,
		IsSuperconducting: true,
		SolenoidCurrentA:  s.solenoidA,
		Ack:               s.ack,
	}
	if live {
		rho := schRhoAt(s.unit, s.tempK)
		ideal := schVoltageFromRho(s.unit, rho, schSampleCurrentMA)
		f.Rho = rho
		f.CurrentMA = schSampleCurrentMA
		f.VoltageUxV = ideal*(1+schNoiseRelSigma*s.gauss()) + schNoiseAbsSigmaV*s.gauss()
		f.IsSuperconducting = s.tempK < schTcOf(s.unit)
	}
	return f
}

type SchubnikovSimulator struct {
	sess *SchubnikovSession
}

func NewSchubnikovSimulator() *SchubnikovSimulator {
	return &SchubnikovSimulator{sess: NewSchubnikovSession()}
}

func (x *SchubnikovSimulator) HandleMessage(msgType string, raw json.RawMessage) {
	var c SchubnikovCommand
	if err := json.Unmarshal(raw, &c); err != nil {
		return
	}
	if c.Type == "" {
		c.Type = msgType
	}
	x.sess.Apply(c)
}

func (x *SchubnikovSimulator) Tick(dt float64) (any, bool) {
	f, send := x.sess.Tick(dt)
	if !send {
		return nil, false
	}
	return SchubnikovEnvelope{Type: EvtState, Payload: f}, true
}
