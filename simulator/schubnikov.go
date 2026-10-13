package simulator

import (
	"encoding/json"
	"math"
	"math/rand"
	"sync"
	"time"
)

// ─────────────────────────────────────────────────────────────────────────────
// Commands, phases, constants
// ─────────────────────────────────────────────────────────────────────────────

const (
	schCmdSetCurve    = "CMD_SET_CURVE"
	schCmdSetUnitMode = "CMD_SET_UNIT_MODE" // legacy (2-mode clients): "mOhm_cm" → curve 1, "uOhm_cm" → curve 2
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

	// Reading noise: relative part is common to every curve, the absolute floor is per curve
	// (see schCurveSpecs.NoiseAbsV) so that small signals stay readable.
	schNoiseRelSigma = 1e-3

	schGridNodeEps = 1e-9

	// Upper bound for commands queued between two simulation ticks (the dispatcher drains
	// at most inboundQueueSize per tick, so this is only a safety net).
	schMaxPending = 256
)

// ─────────────────────────────────────────────────────────────────────────────
// Seven resistivity models (authoritative copy; the React client mirrors them for offline mode)
// ─────────────────────────────────────────────────────────────────────────────

const (
	schCurveCount   = 7
	schDefaultCurve = 1
)

type schKind int

const (
	schKindHopping  schKind = iota // ρ₁(T) = S·(45.44 + 17750/(T+1))
	schKindMetallic                // ρ₂(T) = S·(530 + 0.733·T + 135·exp(−(T−25)/18))
	schKindHTSC                    // ρ(T)  = S·(Rho0 + A·T + B·exp(−T/T0))
)

// schCurveSpec describes one sample. S(T) = 1/(1+exp(−(T−TcK)/WidthK)) switches the resistivity off below Tc.
type schCurveSpec struct {
	Kind      schKind
	Unit      string
	TcK       float64
	WidthK    float64
	Rho0      float64
	A         float64
	B         float64
	T0        float64
	NoiseAbsV float64
}

// Index 0 is unused so that array index == curve number (1…7).
// Curves 3–7 are in mΩ·cm; their parameters live only in this table.
var schCurveSpecs = [schCurveCount + 1]schCurveSpec{
	1: {Kind: schKindHopping, Unit: schUnitMOhmCm, TcK: 22, WidthK: 2.0, NoiseAbsV: 2e-8},
	2: {Kind: schKindMetallic, Unit: schUnitUOhmCm, TcK: 20, WidthK: 1.5, NoiseAbsV: 2e-8},
	3: {Kind: schKindHTSC, Unit: schUnitMOhmCm, TcK: 90, WidthK: 1.2, Rho0: 0.4, A: 0.005, B: 0, T0: 60, NoiseAbsV: 1e-9},
	4: {Kind: schKindHTSC, Unit: schUnitMOhmCm, TcK: 72, WidthK: 1.5, Rho0: 0.9, A: 0.007, B: 1.5, T0: 70, NoiseAbsV: 1e-9},
	5: {Kind: schKindHTSC, Unit: schUnitMOhmCm, TcK: 58, WidthK: 1.8, Rho0: 1.8, A: 0.009, B: 6, T0: 80, NoiseAbsV: 1e-9},
	6: {Kind: schKindHTSC, Unit: schUnitMOhmCm, TcK: 40, WidthK: 2.2, Rho0: 3.5, A: 0.012, B: 18, T0: 90, NoiseAbsV: 1e-9},
	7: {Kind: schKindHTSC, Unit: schUnitMOhmCm, TcK: 28, WidthK: 2.6, Rho0: 6.0, A: 0.015, B: 42, T0: 100, NoiseAbsV: 1e-9},
}

func schValidCurve(id int) bool { return id >= 1 && id <= schCurveCount }

func schLegacyUnitToCurve(unit string) (int, bool) {
	switch unit {
	case schUnitMOhmCm:
		return 1, true
	case schUnitUOhmCm:
		return 2, true
	}
	return 0, false
}

func schSigmoid(x float64) float64 { return 1 / (1 + math.Exp(-x)) }

// schRhoN is the pure model ρ(T) of curve `id` in the curve's native unit.
func schRhoN(id int, t float64) float64 {
	c := schCurveSpecs[id]
	t = math.Max(schTMinK, math.Min(schTMaxK, t))
	s := schSigmoid((t - c.TcK) / c.WidthK)
	if s < schZeroSwitch {
		return 0
	}
	switch c.Kind {
	case schKindHopping:
		return s * (45.44 + 17750/(t+1))
	case schKindMetallic:
		return s * (530 + 0.733*t + 135*math.Exp(-(t-25)/18))
	default:
		return s * (c.Rho0 + c.A*t + c.B*math.Exp(-t/c.T0))
	}
}

func schToOhmCm(unit string) float64 {
	if unit == schUnitUOhmCm {
		return 1e-6
	}
	return 1e-3
}

// 1 – 1.2 – 1.5 – 2 – 2.5 – 3 – 4 – 5 – 6 – 7 – 8 – 10 ladder (same as niceCeil in physicsEngine.js).
var schNiceLadder = [...]float64{1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 7, 8, 10}

func schNiceCeil(x float64) float64 {
	if !(x > 0) {
		return 1
	}
	mag := math.Pow(10, math.Floor(math.Log10(x)))
	n := x / mag
	for _, m := range schNiceLadder {
		if n <= m+1e-9 {
			return m * mag
		}
	}
	return 10 * mag
}

// Per-curve 101-point datasets (0…300 K, 3 K step) and the matching chart y-range.
var (
	schDatasets [schCurveCount + 1][]float64
	schYMax     [schCurveCount + 1]float64
)

func init() {
	for id := 1; id <= schCurveCount; id++ {
		g := make([]float64, schGridPoints)
		peak := 0.0
		for i := range g {
			g[i] = schRhoN(id, float64(i)*schGridStepK)
			peak = math.Max(peak, g[i])
		}
		schDatasets[id] = g
		schYMax[id] = schNiceCeil(peak * 1.06)
	}
}

// schRhoAt returns the dataset value on grid nodes and the model value in between.
func schRhoAt(id int, t float64) float64 {
	idx := int(math.Round(t / schGridStepK))
	if idx >= 0 && idx < schGridPoints && math.Abs(float64(idx)*schGridStepK-t) < schGridNodeEps {
		return schDatasets[id][idx]
	}
	return schRhoN(id, t)
}

func schVoltageFromRho(id int, rhoNative, currentMA float64) float64 {
	return (currentMA * 1e-3) * (rhoNative * schToOhmCm(schCurveSpecs[id].Unit)) * schGeometryFactorPerCm
}

// ─────────────────────────────────────────────────────────────────────────────
// Wire protocol
// ─────────────────────────────────────────────────────────────────────────────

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
	Curve            int     `json:"curve"`
	UnitMode         string  `json:"unitMode,omitempty"` // legacy
	StartK           float64 `json:"startK"`
	RateKPerS        float64 `json:"rateKPerS"`
	Mode             string  `json:"mode"`
	SolenoidCurrentA float64 `json:"solenoidCurrentA"`
}

type SchubnikovFrame struct {
	Phase             SchubnikovPhase `json:"phase"`
	Curve             int             `json:"curve"`
	Unit              string          `json:"unit"`
	YMax              float64         `json:"yMax"`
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

// ─────────────────────────────────────────────────────────────────────────────
// Session: authoritative state machine
// ─────────────────────────────────────────────────────────────────────────────

type SchubnikovSession struct {
	mu    sync.Mutex
	rng   *rand.Rand
	noisy bool

	pending []SchubnikovCommand // commands received since the last tick, applied in arrival order

	phase     SchubnikovPhase
	curve     int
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
		curve: schDefaultCurve,
		rate:  schDefaultRate,
		dirty: true,
	}
}

func (s *SchubnikovSession) resetLocked() {
	s.phase = schPhaseIdle
	s.tempK = s.startK
	s.lowerT, s.progress, s.elapsed = 0, 0, 0
}

func (s *SchubnikovSession) canSwitchCurveLocked() bool {
	return s.phase == schPhaseIdle || s.phase == schPhaseCompleted
}

// Enqueue is safe to call from any goroutine; the command is applied at the start of the next Tick.
func (s *SchubnikovSession) Enqueue(c SchubnikovCommand) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) >= schMaxPending {
		s.pending = s.pending[1:]
	}
	s.pending = append(s.pending, c)
	s.dirty = true
}

// Apply runs a command immediately (kept for direct callers and tests).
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
			s.resetLocked()
		}

	case schCmdSetUnitMode:
		var p struct {
			UnitMode string `json:"unitMode"`
		}
		if json.Unmarshal(c.Payload, &p) == nil && s.canSwitchCurveLocked() {
			if id, ok := schLegacyUnitToCurve(p.UnitMode); ok {
				s.curve = id
				s.resetLocked()
			}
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
		if schValidCurve(p.Curve) {
			s.curve = p.Curve
		} else if id, ok := schLegacyUnitToCurve(p.UnitMode); ok {
			s.curve = id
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

// Tick applies queued commands, advances the sweep by dt and returns a frame when something changed.
func (s *SchubnikovSession) Tick(dt float64) (SchubnikovFrame, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.drainPendingLocked()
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
	spec := schCurveSpecs[s.curve]
	live := s.phase == schPhaseMeasuring || s.phase == schPhaseCompleted
	f := SchubnikovFrame{
		Phase:             s.phase,
		Curve:             s.curve,
		Unit:              spec.Unit,
		YMax:              schYMax[s.curve],
		Timestamp:         s.elapsed,
		LowerProgress:     s.progress,
		TemperatureK:      s.tempK,
		IsSuperconducting: true,
		SolenoidCurrentA:  s.solenoidA,
		Ack:               s.ack,
	}
	if live {
		rho := schRhoAt(s.curve, s.tempK)
		ideal := schVoltageFromRho(s.curve, rho, schSampleCurrentMA)
		f.Rho = rho
		f.CurrentMA = schSampleCurrentMA
		f.VoltageUxV = ideal*(1+schNoiseRelSigma*s.gauss()) + spec.NoiseAbsV*s.gauss()
		f.IsSuperconducting = s.tempK < spec.TcK
	}
	return f
}

// ─────────────────────────────────────────────────────────────────────────────
// LabSimulator adapter
// ─────────────────────────────────────────────────────────────────────────────

type SchubnikovSimulator struct {
	sess *SchubnikovSession
}

func NewSchubnikovSimulator() *SchubnikovSimulator {
	return &SchubnikovSimulator{sess: NewSchubnikovSession()}
}

// HandleMessage only parses and queues; the state change happens inside Tick under the session mutex.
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

// FlushCommands applies queued commands right away (dt = 0) so the client's ack and the new
// state come back without waiting for the next 60 Hz tick.
func (x *SchubnikovSimulator) FlushCommands() (any, bool) {
	return x.Tick(0)
}
