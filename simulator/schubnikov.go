package simulator

import (
	"encoding/json"
	"math"
	"math/rand"
	"sync"
	"time"
)

const (
	schCmdSetCurve   = "CMD_SET_CURVE"
	schCmdSetField   = "CMD_SET_FIELD"
	schCmdStartSweep = "CMD_START_SWEEP"
	schCmdStep       = "CMD_STEP"
	schCmdStop       = "CMD_STOP"
	schCmdReset      = "CMD_RESET"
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
	schTMinK               = 0.0
	schTMaxK               = 300.0
	schSweepPoints         = 100
	schGridStepK           = (schTMaxK - schTMinK) / (schSweepPoints - 1)
	schBoltzmannEVPerK     = 8.617e-5
	schStartK              = 0.0
	schSweepRateKPerS      = 10.0
	schLowerDurationS      = 6.0
	schFieldMinOe          = 7.0
	schFieldMaxOe          = 14.0
	schFieldStepOe         = 1.0
	schFieldDefaultOe      = schFieldMinOe
	schMagnetoCoeffPerOe2  = 2e-4
	schSolenoidOePerAmp    = 1330.0
	schSampleCurrentMA     = 10.0
	schProbeSpacingCm      = 0.34
	schCrossSectionCm2     = 0.6 * 0.4
	schGeometryFactorPerCm = schProbeSpacingCm / schCrossSectionCm2
	schNoiseRelSigma       = 1e-3
	schMaxPending          = 256
)

const (
	schCurveCount   = 8
	schDefaultCurve = 1
)

const (
	schRhoSourceDataset = iota
	schRhoSourceFormula
)

const schRhoSource = schRhoSourceDataset

type schCurveSpec struct {
	TpK   float64
	Rho0  float64
	Rho2  float64
	C     float64
	EaEV  float64
	TCutK float64

	NoiseAbsMV float64
}

var schCurveSpecs = [schCurveCount + 1]schCurveSpec{
	1: {TpK: 92, Rho2: 0.002127, C: 0.004041, EaEV: 0.03076, NoiseAbsMV: 2e-5},
	2: {TpK: 82, Rho2: 0.003718, C: 0.00563, EaEV: 0.02821, NoiseAbsMV: 2e-5},
	3: {TpK: 72, Rho2: 0.006752, C: 0.008536, EaEV: 0.02508, NoiseAbsMV: 2e-5},
	4: {TpK: 65, Rho2: 0.01183, C: 0.01583, EaEV: 0.02175, NoiseAbsMV: 2e-5},
	5: {TpK: 48, Rho2: 0.04557, C: 0.039, EaEV: 0.01666, NoiseAbsMV: 2e-5},
	6: {TpK: 38, Rho2: 0.1316, C: 0.09702, EaEV: 0.01291, NoiseAbsMV: 2e-5},
	7: {TpK: 28, Rho2: 0.8036, C: 0.2888, EaEV: 0.01051, NoiseAbsMV: 2e-5},
	8: {TpK: 0, TCutK: 15, C: 1.65, EaEV: 0.004768, NoiseAbsMV: 2e-5},
}

func schGridTemp(i int) float64 {
	return schTMinK + float64(i)*(schTMaxK-schTMinK)/float64(schSweepPoints-1)
}

func schValidCurve(id int) bool { return id >= 1 && id <= schCurveCount }

func schClamp(v, lo, hi float64) float64 { return math.Min(hi, math.Max(lo, v)) }

func schNormalizeField(h float64) (float64, bool) {
	if math.IsNaN(h) || math.IsInf(h, 0) {
		return 0, false
	}
	steps := math.Round((h - schFieldMinOe) / schFieldStepOe)
	return schClamp(schFieldMinOe+steps*schFieldStepOe, schFieldMinOe, schFieldMaxOe), true
}

func schCurveForField(h float64) int {
	c := int(math.Round((h-schFieldMinOe)/schFieldStepOe)) + 1
	if c < 1 {
		return 1
	}
	if c > schCurveCount {
		return schCurveCount
	}
	return c
}

func schFieldForCurve(id int) float64 {
	return schFieldMinOe + float64(id-1)*schFieldStepOe
}

func schSolenoidCurrentA(h float64) float64 { return h / schSolenoidOePerAmp }

func schMagnetoFactor(h float64) float64 { return 1 + schMagnetoCoeffPerOe2*h*h }

func schRhoFormula(id int, t float64) float64 {
	c := schCurveSpecs[id]
	t = math.Max(c.TCutK, math.Max(schTMinK, math.Min(schTMaxK, t)))
	if t <= c.TpK {
		return c.Rho0 + c.Rho2*t*t
	}
	return c.C * t * math.Exp(c.EaEV/(schBoltzmannEVPerK*t))
}

func schRhoDataset(id int, t float64) float64 {
	t = math.Max(schTMinK, math.Min(schTMaxK, t))
	u := (t - schTMinK) / schGridStepK
	if r := math.Round(u); math.Abs(u-r) < 1e-9 {
		return schRhoDatasetTable[id][int(r)]
	}
	i := int(math.Floor(u))
	if i >= schSweepPoints-1 {
		return schRhoDatasetTable[id][schSweepPoints-1]
	}
	f := u - float64(i)
	return schRhoDatasetTable[id][i]*(1-f) + schRhoDatasetTable[id][i+1]*f
}

func schRhoZeroField(id int, t float64) float64 {
	if schRhoSource == schRhoSourceFormula {
		return schRhoFormula(id, t)
	}
	return schRhoDataset(id, t)
}

func schRhoModel(id int, t, fieldH float64) float64 {
	return schRhoZeroField(id, t) * schMagnetoFactor(fieldH)
}

func schResistanceFromRho(rhoMOhmCm float64) float64 {
	return rhoMOhmCm * 1e-3 * schGeometryFactorPerCm
}

func schVoltageFromResistance(rOhm, currentMA float64) float64 { return currentMA * rOhm }

func schResistanceFromVoltage(uMV, currentMA float64) float64 {
	if currentMA <= 0 {
		return 0
	}
	return uMV / currentMA
}

func schResistivityFromResistance(rOhm float64) float64 {
	return rOhm / schGeometryFactorPerCm * 1e3
}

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
	Curve  int      `json:"curve"`
	Mode   string   `json:"mode"`
	FieldH *float64 `json:"fieldH"`
}

type SchubnikovMeasurement struct {
	CurrentI       float64 `json:"currentI"`
	FieldH         float64 `json:"fieldH"`
	VoltageU       float64 `json:"voltageU"`
	ResistanceR    float64 `json:"resistanceR"`
	ResistivityRho float64 `json:"resistivityRho"`
}

type SchubnikovSweepPoint struct {
	Index             int     `json:"index"`
	Curve             int     `json:"curve"`
	TemperatureK      float64 `json:"temperatureK"`
	IsSuperconducting bool    `json:"isSuperconducting"`
	SchubnikovMeasurement
}

type SchubnikovFrame struct {
	Phase             SchubnikovPhase `json:"phase"`
	Mode              string          `json:"mode"`
	Curve             int             `json:"curve"`
	Timestamp         float64         `json:"timestamp"`
	LowerProgress     float64         `json:"lowerProgress"`
	TemperatureK      float64         `json:"temperatureK"`
	IsSuperconducting bool            `json:"isSuperconducting"`
	SolenoidCurrentA  float64         `json:"solenoidCurrentA"`
	SchubnikovMeasurement
	Points      []SchubnikovSweepPoint `json:"points,omitempty"`
	Registered  int                    `json:"registered"`
	TotalPoints int                    `json:"totalPoints"`
	Ack         int64                  `json:"ack"`
}

func schMeasure(curve int, tK, fieldH float64, live bool, z1, z2 float64) SchubnikovMeasurement {
	m := SchubnikovMeasurement{FieldH: fieldH}
	if !live {
		return m
	}
	spec := schCurveSpecs[curve]
	i := schSampleCurrentMA
	ideal := schVoltageFromResistance(schResistanceFromRho(schRhoModel(curve, tK, fieldH)), i)
	u := math.Max(0, ideal*(1+schNoiseRelSigma*z1)+spec.NoiseAbsMV*z2)
	r := schResistanceFromVoltage(u, i)

	m.CurrentI = i
	m.VoltageU = u
	m.ResistanceR = r
	m.ResistivityRho = schResistivityFromResistance(r)
	return m
}

type SchubnikovSession struct {
	mu    sync.Mutex
	rng   *rand.Rand
	noisy bool

	pending  []SchubnikovCommand
	phase    SchubnikovPhase
	curve    int
	discrete bool
	fieldH   float64

	tempK    float64
	lowerT   float64
	progress float64
	elapsed  float64

	nextPoint int
	outbox    []SchubnikovSweepPoint
	recorded  []SchubnikovSweepPoint

	ack   int64
	dirty bool
}

func NewSchubnikovSession() *SchubnikovSession {
	return &SchubnikovSession{
		rng:    rand.New(rand.NewSource(time.Now().UnixNano())),
		noisy:  true,
		phase:  schPhaseIdle,
		curve:  schDefaultCurve,
		fieldH: schFieldDefaultOe,
		tempK:  schStartK,
		dirty:  true,
	}
}

func (s *SchubnikovSession) resetLocked() {
	s.phase = schPhaseIdle
	s.tempK = schStartK
	s.lowerT, s.progress, s.elapsed = 0, 0, 0
	s.nextPoint = 0
	s.outbox = nil
	s.recorded = nil
}

func (s *SchubnikovSession) emitDueLocked() {
	for s.nextPoint < schSweepPoints && s.tempK >= schGridTemp(s.nextPoint)-1e-9 {
		i := s.nextPoint
		s.nextPoint++
		t := schGridTemp(i)
		m := schMeasure(s.curve, t, s.fieldH, true, s.gauss(), s.gauss())
		p := SchubnikovSweepPoint{
			Index:                 i,
			Curve:                 s.curve,
			TemperatureK:          t,
			IsSuperconducting:     false,
			SchubnikovMeasurement: m,
		}
		s.outbox = append(s.outbox, p)
		s.recorded = append(s.recorded, p)
	}
}

func (s *SchubnikovSession) canSwitchCurveLocked() bool {
	return s.phase == schPhaseIdle || s.phase == schPhaseCompleted
}

func (s *SchubnikovSession) setFieldLocked(h float64) {
	curve := schCurveForField(h)
	changed := curve != s.curve || h != s.fieldH
	s.curve = curve
	s.fieldH = h
	if changed {
		s.resetLocked()
	}
}

func (s *SchubnikovSession) Enqueue(c SchubnikovCommand) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) >= schMaxPending {
		s.pending = s.pending[1:]
	}
	s.pending = append(s.pending, c)
	s.dirty = true
}

func (s *SchubnikovSession) Apply(c SchubnikovCommand) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applyLocked(c)
}

func (s *SchubnikovSession) drainPendingLocked() {
	if len(s.pending) == 0 {
		return
	}
	for _, c := range s.pending {
		s.applyLocked(c)
	}
	s.pending = s.pending[:0]
}

func (s *SchubnikovSession) applyLocked(c SchubnikovCommand) {
	if c.Seq > s.ack {
		s.ack = c.Seq
	}
	s.dirty = true

	switch c.Type {
	case schCmdSetCurve:
		var p struct {
			Curve int `json:"curve"`
		}
		if json.Unmarshal(c.Payload, &p) == nil && schValidCurve(p.Curve) && s.canSwitchCurveLocked() {
			s.curve = p.Curve
			s.fieldH = schFieldForCurve(p.Curve)
			s.resetLocked()
		}

	case schCmdSetField:
		var p struct {
			FieldH *float64 `json:"fieldH"`
		}
		if json.Unmarshal(c.Payload, &p) == nil && p.FieldH != nil && s.canSwitchCurveLocked() {
			if h, ok := schNormalizeField(*p.FieldH); ok {
				s.setFieldLocked(h)
			}
		}

	case schCmdStartSweep:
		var p SchubnikovStartPayload
		if s.phase != schPhaseIdle || json.Unmarshal(c.Payload, &p) != nil {
			return
		}
		fieldApplied := false
		if p.FieldH != nil {
			if h, ok := schNormalizeField(*p.FieldH); ok {
				s.fieldH = h
				s.curve = schCurveForField(h)
				fieldApplied = true
			}
		}
		if !fieldApplied && schValidCurve(p.Curve) {
			s.curve = p.Curve
			s.fieldH = schFieldForCurve(p.Curve)
		}
		s.discrete = p.Mode == schModeDiscrete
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
	if s.nextPoint < schSweepPoints {
		s.tempK = schGridTemp(s.nextPoint)
		s.emitDueLocked()
	}
	if s.nextPoint >= schSweepPoints {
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
			s.tempK = schStartK
			s.emitDueLocked()
		}
		return true

	case s.phase == schPhaseMeasuring && !s.discrete:
		s.elapsed += dt
		s.tempK = math.Min(schTMaxK, s.tempK+schSweepRateKPerS*dt)
		s.emitDueLocked()
		if s.nextPoint >= schSweepPoints {
			s.phase = schPhaseCompleted
		}
		return true
	}
	return false
}

func (s *SchubnikovSession) Tick(dt float64) (SchubnikovFrame, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.drainPendingLocked()
	moved := s.advanceLocked(dt)
	if !moved && !s.dirty {
		return SchubnikovFrame{}, false
	}
	s.dirty = false
	f := s.frameLocked()
	f.Points, s.outbox = s.outbox, nil
	return f, true
}

func (s *SchubnikovSession) Snapshot() SchubnikovFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.frameLocked()
}

func (s *SchubnikovSession) RecordedPoints() []SchubnikovSweepPoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SchubnikovSweepPoint(nil), s.recorded...)
}

func (s *SchubnikovSession) gauss() float64 {
	if !s.noisy {
		return 0
	}
	return s.rng.NormFloat64()
}

func (s *SchubnikovSession) frameLocked() SchubnikovFrame {
	live := s.phase == schPhaseMeasuring || s.phase == schPhaseCompleted

	var z1, z2 float64
	if live {
		z1, z2 = s.gauss(), s.gauss()
	}

	mode := schModeContinuous
	if s.discrete {
		mode = schModeDiscrete
	}

	f := SchubnikovFrame{
		Phase:             s.phase,
		Mode:              mode,
		Curve:             s.curve,
		Timestamp:         s.elapsed,
		LowerProgress:     s.progress,
		TemperatureK:      s.tempK,
		IsSuperconducting: false,
		SolenoidCurrentA:  schSolenoidCurrentA(s.fieldH),
		Registered:        s.nextPoint,
		TotalPoints:       schSweepPoints,
		Ack:               s.ack,
	}
	f.SchubnikovMeasurement = schMeasure(s.curve, s.tempK, s.fieldH, live, z1, z2)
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
	x.sess.Enqueue(c)
}

func (x *SchubnikovSimulator) Tick(dt float64) (any, bool) {
	f, send := x.sess.Tick(dt)
	if !send {
		return nil, false
	}
	return SchubnikovEnvelope{Type: EvtState, Payload: f}, true
}

func (x *SchubnikovSimulator) FlushCommands() (any, bool) {
	return x.Tick(0)
}
