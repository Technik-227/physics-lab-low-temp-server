package simulator

import (
	"encoding/json"
	"math"
	"math/rand"
	"time"
)

// Field/Angle Lab models the angular magnetoresistance of an anisotropic
// cuprate: because these materials are quasi-2D, only the field component
// along the crystalline c-axis effectively suppresses and broadens the
// superconducting transition, so rotating the sample from field-parallel
// to field-perpendicular at fixed |H| sweeps Tc back up toward its
// zero-field value. This is the standard scaled-effective-field
// approximation for anisotropic type-II superconductors.
//
// Command type strings are assumed to be SET_FIELD, SET_ANGLE,
// SET_TEMPERATURE, START_SWEEP, STOP (optionally "CMD_"-prefixed).
const (
	fieldCmdSetField   = "SET_FIELD"
	fieldCmdSetAngle   = "SET_ANGLE"
	fieldCmdSetTemp    = "SET_TEMPERATURE"
	fieldCmdStartSweep = "START_SWEEP"
	fieldCmdStop       = "STOP"
)

const (
	fieldMinOe = 0.0
	fieldMaxOe = 90000.0 // 9 T

	// Representative suppression/broadening coefficients for the
	// effective (c-axis-projected) field, in K per kOe.
	fieldDTcDKOe     = 0.35
	fieldWidthPerKOe = 0.4

	fieldNoiseFraction = 0.005
)

// FieldFrame is the flat telemetry frame for /ws/field.
type FieldFrame struct {
	Phase              string  `json:"phase"`
	TimeS              float64 `json:"timeS"`
	FieldOe            float64 `json:"fieldOe"`
	AngleDeg           float64 `json:"angleDeg"`
	TemperatureK       float64 `json:"temperatureK"`
	TargetTemperatureK float64 `json:"targetTemperatureK"`
	CriticalTempK      float64 `json:"criticalTempK"`
	RhoCMOhmCm         float64 `json:"rhoCMOhmCm"`
	Regime             string  `json:"regime"`
	IsSuperconducting  bool    `json:"isSuperconducting"`
}

type fieldCommand struct {
	FieldOe  float64 `json:"fieldOe"`
	AngleDeg float64 `json:"angleDeg"`
	TargetTK float64 `json:"targetTK"`
	FromK    float64 `json:"fromK"`
	ToK      float64 `json:"toK"`
	RateKmin float64 `json:"rateKmin"`
}

// FieldSimulator is the per-connection engine backing /ws/field.
type FieldSimulator struct {
	baseSample Sample // zero-field reference parameters

	phase         string
	timeS         float64
	fieldOe       float64
	angleDeg      float64
	temperatureK  float64
	targetTempK   float64
	sweepFromK    float64
	sweepToK      float64
	sweepRateKmin float64

	rng *rand.Rand
}

// NewFieldSimulator constructs a fresh, isolated Field/Angle Lab engine
// for a single connection.
func NewFieldSimulator() LabSimulator {
	return &FieldSimulator{
		baseSample: Sample{
			ID: 0, X: 0.00,
			TcK: 91.0, AlphaStar: 0.0028, DeltaStarEV: 0.0095,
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

// effectiveFieldKOe projects the applied field onto the c-axis: 0 deg is
// defined as field parallel to c-axis (maximum suppression), 90 deg as
// field in the ab-plane (negligible suppression).
func (sim *FieldSimulator) effectiveFieldKOe() float64 {
	rad := sim.angleDeg * math.Pi / 180.0
	return (sim.fieldOe / 1000.0) * math.Abs(math.Cos(rad))
}

func (sim *FieldSimulator) sampleAtField() (Sample, float64) {
	s := sim.baseSample
	hEff := sim.effectiveFieldKOe()
	s.TcK = math.Max(0, s.TcK-fieldDTcDKOe*hEff)
	extraWidth := fieldWidthPerKOe * hEff
	return s, extraWidth
}

// HandleMessage implements LabSimulator.
func (sim *FieldSimulator) HandleMessage(msgType string, raw json.RawMessage) {
	var cmd fieldCommand
	payload := ExtractPayload(raw)
	if len(payload) > 0 {
		_ = json.Unmarshal(payload, &cmd)
	}

	switch NormalizeCmdType(msgType) {
	case fieldCmdSetField:
		sim.phase = PhaseManual
		sim.fieldOe = clamp(cmd.FieldOe, fieldMinOe, fieldMaxOe)

	case fieldCmdSetAngle:
		sim.phase = PhaseManual
		sim.angleDeg = math.Mod(cmd.AngleDeg, 360)

	case fieldCmdSetTemp:
		sim.phase = PhaseManual
		sim.targetTempK = clamp(cmd.TargetTK, sampleMinK, sampleMaxK)
		sim.temperatureK = sim.targetTempK

	case fieldCmdStartSweep:
		sim.sweepFromK = clamp(cmd.FromK, sampleMinK, sampleMaxK)
		sim.sweepToK = clamp(cmd.ToK, sampleMinK, sampleMaxK)
		sim.sweepRateKmin = math.Max(0.1, cmd.RateKmin)
		sim.temperatureK = sim.sweepFromK
		sim.targetTempK = sim.sweepToK
		sim.timeS = 0
		sim.phase = PhaseSweeping

	case fieldCmdStop:
		sim.phase = PhaseIdle
		sim.targetTempK = sim.temperatureK
	}
}

// Tick implements LabSimulator.
func (sim *FieldSimulator) Tick(dt float64) (any, bool) {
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

	sample, extraWidth := sim.sampleAtField()
	rho, regime, isSC := computeRhoCWithExtraWidth(sample, sim.temperatureK, extraWidth)

	noise := 1 + (sim.rng.Float64()*2-1)*fieldNoiseFraction
	rhoNoisy := rho * noise
	if isSC {
		rhoNoisy = 0
	}

	frame := FieldFrame{
		Phase:              sim.phase,
		TimeS:              sim.timeS,
		FieldOe:            sim.fieldOe,
		AngleDeg:           sim.angleDeg,
		TemperatureK:       sim.temperatureK,
		TargetTemperatureK: sim.targetTempK,
		CriticalTempK:      sample.TcK,
		RhoCMOhmCm:         rhoNoisy,
		Regime:             string(regime),
		IsSuperconducting:  isSC,
	}
	return frame, true
}