package simulator

import (
	"encoding/json"
	"math"
	"strings"
)
const (
	pbPhaseIdle      = "IDLE"
	pbPhaseCooling   = "COOLING"
	pbPhaseMeasuring = "MEASURING"
	pbPhaseCompleted = "COMPLETED"

	pbModeContinuous = "continuous"
	pbModeDiscrete   = "discrete"

	pbEvtState     = "STATE"
	pbEvtCurveData = "CURVE_DATA"

	pbCmdSetCurve   = "SET_CURVE"
	pbCmdSetField   = "SET_FIELD"
	pbCmdStartSweep = "START_SWEEP"
	pbCmdStep       = "STEP"
	pbCmdStop       = "STOP"
	pbCmdReset      = "RESET"
	pbCmdGetCurve   = "GET_CURVE"
)

const (
	pbBathK = 4.2
	pbTcK   = 7.2
	hc0Oe   = 306.0

	solenoidOePerAmp = 650.0
	rodDiameterM     = 0.00435
	tapGapM          = 0.05

	thermocoupleSeebeckUVPerK = 16.0

	pbHeaterOhm     = 120.0
	pbBreakawayOhm  = 80.0
	pbBreakawayMWPK = 0.35
)

const (
	pbDatasetPoints = 100
	pbSweepPoints   = pbDatasetPoints
	pbGridStepK     = 0.1
	pbSweepStartK   = 0.0
	pbMergeK        = 4.6

	pbCooldownS     = 3.0 
	pbSweepRateKPS  = 0.4 
	pbGridEpsK      = 1e-9 
	pbActiveDivisor = 3   
	pbIdleDivisor   = 20  
)

var sampleAreaM2 = math.Pi * math.Pow(rodDiameterM/2, 2)
var pbFieldOptions = [...]float64{350, 0}

func pbFieldForCurve(curve int) float64 {
	if curve < 1 || curve > len(pbFieldOptions) {
		return pbFieldOptions[0]
	}
	return pbFieldOptions[curve-1]
}

func pbCurveForField(fieldOe float64) int {
	best := 0
	for i := range pbFieldOptions {
		if math.Abs(pbFieldOptions[i]-fieldOe) < math.Abs(pbFieldOptions[best]-fieldOe) {
			best = i
		}
	}
	return best + 1
}

var pbLambdaNTable = [pbDatasetPoints]float64{
	0.00, 7.13, 14.79, 22.65, 30.63, 38.68, 46.74, 54.76, 62.69, 70.46,
	78.00, 85.24, 92.10, 98.51, 104.38, 109.67, 114.30, 118.24, 121.45, 123.92,
	125.66, 126.67, 127.00, 126.69, 125.79, 124.36, 122.48, 120.20, 117.59, 114.72,
	111.64, 108.41, 105.07, 101.67, 98.24, 94.81, 91.42, 88.07, 84.79, 81.59,
	78.49, 75.48, 72.57, 69.77, 67.07, 64.48, 62.00, 59.62, 57.35, 55.17,
	53.09, 51.10, 49.20, 47.39, 45.66, 44.00, 42.42, 40.92, 39.48, 38.11,
	36.79, 35.54, 34.34, 33.20, 32.10, 31.06, 30.05, 29.09, 28.18, 27.30,
	26.45, 25.65, 24.87, 24.13, 23.42, 22.73, 22.08, 21.45, 20.84, 20.26,
	19.70, 19.16, 18.64, 18.14, 17.66, 17.19, 16.75, 16.32, 15.90, 15.50,
	15.11, 14.74, 14.38, 14.03, 13.69, 13.37, 13.05, 12.75, 12.46, 12.17,
}

var pbLambdaSCTable = [pbDatasetPoints]float64{
	0.00, 0.01, 0.06, 0.15, 0.29, 0.47, 0.70, 0.99, 1.32, 1.71,
	2.16, 2.66, 3.22, 3.85, 4.53, 5.27, 6.07, 6.94, 7.87, 8.86,
	9.92, 11.05, 12.24, 13.49, 14.82, 16.21, 17.67, 19.20, 20.80, 22.47,
	24.21, 26.02, 27.90, 29.86, 31.88, 33.98, 36.16, 38.40, 40.72, 43.12,
	45.59, 48.13, 50.75, 53.45, 56.22, 59.07, 62.00, 59.62, 57.35, 55.17,
	53.09, 51.10, 49.20, 47.39, 45.66, 44.00, 42.42, 40.92, 39.48, 38.11,
	36.79, 35.54, 34.34, 33.20, 32.10, 31.06, 30.05, 29.09, 28.18, 27.30,
	26.45, 25.65, 24.87, 24.13, 23.42, 22.73, 22.08, 21.45, 20.84, 20.26,
	19.70, 19.16, 18.64, 18.14, 17.66, 17.19, 16.75, 16.32, 15.90, 15.50,
	15.11, 14.74, 14.38, 14.03, 13.69, 13.37, 13.05, 12.75, 12.46, 12.17,
}

var pbSlopesN, pbSlopesSC [pbDatasetPoints]float64

func init() {
	pbSlopesN = pbMonotoneSlopes(&pbLambdaNTable)
	pbSlopesSC = pbMonotoneSlopes(&pbLambdaSCTable)
}

func pbSign(x float64) float64 {
	switch {
	case x > 0:
		return 1
	case x < 0:
		return -1
	}
	return 0
}

func pbMonotoneSlopes(y *[pbDatasetPoints]float64) [pbDatasetPoints]float64 {
	var d [pbDatasetPoints]float64
	var delta [pbDatasetPoints - 1]float64
	for i := range delta {
		delta[i] = (y[i+1] - y[i]) / pbGridStepK
	}
	n := pbDatasetPoints
	for i := 1; i < n-1; i++ {
		if delta[i-1]*delta[i] <= 0 {
			d[i] = 0
		} else {
			d[i] = 2 * delta[i-1] * delta[i] / (delta[i-1] + delta[i])
		}
	}
	end := func(d0, d1 float64) float64 {
		t := (3*d0 - d1) / 2
		if pbSign(t) != pbSign(d0) {
			return 0
		}
		if pbSign(d0) != pbSign(d1) && math.Abs(t) > 3*math.Abs(d0) {
			return 3 * d0
		}
		return t
	}
	d[0] = end(delta[0], delta[1])
	d[n-1] = end(delta[n-2], delta[n-3])
	return d
}

func pbInterp(y *[pbDatasetPoints]float64, d *[pbDatasetPoints]float64, tK float64) float64 {
	if !(tK > 0) {
		return 0
	}
	pos := tK / pbGridStepK
	last := float64(pbDatasetPoints - 1)
	if pos >= last-1e-9 {
		return y[pbDatasetPoints-1]
	}
	if r := math.Round(pos); math.Abs(pos-r) < 1e-9 {
		return y[int(r)]
	}
	i := int(math.Floor(pos))
	t := pos - float64(i)
	t2, t3 := t*t, t*t*t
	h := pbGridStepK
	return (2*t3-3*t2+1)*y[i] + (t3-2*t2+t)*h*d[i] + (-2*t3+3*t2)*y[i+1] + (t3-t2)*h*d[i+1]
}

func pbLambdaN(tK float64) float64  { return pbInterp(&pbLambdaNTable, &pbSlopesN, tK) }
func pbLambdaSC(tK float64) float64 { return pbInterp(&pbLambdaSCTable, &pbSlopesSC, tK) }

func pbGridT(i int) float64 { return pbSweepStartK + float64(i)/10 }

func pbIsSuperconducting(tK, fieldOe float64) bool {
	if !(tK < pbTcK) {
		return false
	}
	r := math.Max(tK, 0) / pbTcK
	return math.Max(0, fieldOe) < hc0Oe*(1-r*r)
}

func pbLambdaAt(tK, fieldOe float64) (lambda float64, sc bool) {
	sc = pbIsSuperconducting(tK, fieldOe)
	if sc {
		return pbLambdaSC(tK), true
	}
	return pbLambdaN(tK), false
}

func pbDeltaFraction(tK float64) float64 { return 0.05 + 0.01*math.Sin(17*tK) }

type pbEnvelope struct {
	Type    string `json:"type"`
	Payload any    `json:"payload"`
}

type pbPoint struct {
	Index             int     `json:"index"`
	Curve             int     `json:"curve"`
	TemperatureK      float64 `json:"temperatureK"`
	IsSuperconducting bool    `json:"isSuperconducting"`
	FieldH            float64 `json:"fieldH"`
	PowerMW           float64 `json:"powerMW"`
	VoltageV          float64 `json:"voltageV"`
	CurrentMA         float64 `json:"currentMA"`
	DeltaTK           float64 `json:"deltaTK"`
	ThermocoupleUV    float64 `json:"thermocoupleUV"`
	LambdaWmK         float64 `json:"lambdaWmK"`
}

type pbFrame struct {
	Ack               int64     `json:"ack"`
	Phase             string    `json:"phase"`
	Mode              string    `json:"mode"`
	Curve             int       `json:"curve"`
	FieldH            float64   `json:"fieldH"`
	SolenoidCurrentA  float64   `json:"solenoidCurrentA"`
	TemperatureK      float64   `json:"temperatureK"`
	CooldownProgress  float64   `json:"cooldownProgress"`
	Timestamp         float64   `json:"timestamp"`
	IsSuperconducting bool      `json:"isSuperconducting"`
	GradientPowerMW   float64   `json:"gradientPowerMW"`
	GradientVoltageV  float64   `json:"gradientVoltageV"`
	GradientCurrentMA float64   `json:"gradientCurrentMA"`
	BreakawayPowerMW  float64   `json:"breakawayPowerMW"`
	BreakawayVoltageV float64   `json:"breakawayVoltageV"`
	BreakawayCurrentMA float64  `json:"breakawayCurrentMA"`
	DeltaTK           float64   `json:"deltaTK"`
	ThermocoupleUV    float64   `json:"thermocoupleUV"`
	ThermometerOhm    float64   `json:"thermometerOhm"`
	LambdaWmK         float64   `json:"lambdaWmK"`
	Registered        int       `json:"registered"`
	Points            []pbPoint `json:"points,omitempty"`
}

type pbCurveData struct {
	TemperatureK []float64 `json:"temperatureK"`
	LambdaSC     []float64 `json:"lambdaSC"`
	LambdaN      []float64 `json:"lambdaN"`  
}

type pbCommand struct {
	Seq     int64           `json:"seq"`
	Curve   *int            `json:"curve"`
	FieldH  *float64        `json:"fieldH"`
	Mode    string          `json:"mode"`
	Payload json.RawMessage `json:"payload"`
}

type ThermalSimulator struct {
	phase      string
	mode       string
	curve      int
	fieldH     float64
	tempK      float64
	elapsedS   float64
	coolS      float64
	registered int

	lastAck   int64
	ackDirty  bool
	tickCount int

	pending []pbPoint
	events  []any
}

func NewThermalSimulator() LabSimulator {
	sim := &ThermalSimulator{}
	sim.resetAll()
	return sim
}

func (s *ThermalSimulator) resetAll() {
	s.phase = pbPhaseIdle
	s.mode = pbModeContinuous
	if s.curve < 1 || s.curve > len(pbFieldOptions) {
		s.curve = 1
	}
	s.fieldH = pbFieldForCurve(s.curve)
	s.tempK = pbBathK
	s.elapsedS = 0
	s.coolS = 0
	s.registered = 0
	s.pending = nil
}

func (s *ThermalSimulator) canReconfigure() bool {
	return s.phase == pbPhaseIdle || s.phase == pbPhaseCompleted
}

func (s *ThermalSimulator) selectCurve(curve int) {
	if curve < 1 || curve > len(pbFieldOptions) {
		return
	}
	s.curve = curve
	s.fieldH = pbFieldForCurve(curve)
}

func (s *ThermalSimulator) selectField(fieldOe float64) {
	if math.IsNaN(fieldOe) || math.IsInf(fieldOe, 0) {
		return
	}
	s.selectCurve(pbCurveForField(fieldOe))
}

func (s *ThermalSimulator) DrainEvents() []any {
	if len(s.events) == 0 {
		return nil
	}
	out := s.events
	s.events = nil
	return out
}

func (s *ThermalSimulator) FlushCommands() (any, bool) {
	if !s.ackDirty {
		return nil, false
	}
	s.ackDirty = false
	return s.envelope(s.takePending()), true
}

func (s *ThermalSimulator) HandleMessage(msgType string, raw json.RawMessage) {
	var cmd pbCommand
	_ = json.Unmarshal(raw, &cmd)
	if len(cmd.Payload) > 0 {
		var inner pbCommand
		if json.Unmarshal(cmd.Payload, &inner) == nil {
			if inner.Curve != nil {
				cmd.Curve = inner.Curve
			}
			if inner.FieldH != nil {
				cmd.FieldH = inner.FieldH
			}
			if inner.Mode != "" {
				cmd.Mode = inner.Mode
			}
		}
	}

	name := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(msgType)), "CMD_")
	switch name {
	case pbCmdGetCurve:
		s.events = append(s.events, pbEnvelope{Type: pbEvtCurveData, Payload: pbBuildCurveData()})
		return
	case pbCmdSetCurve:
		if s.canReconfigure() && cmd.Curve != nil {
			s.selectCurve(*cmd.Curve)
		}
	case pbCmdSetField:
		if s.canReconfigure() && cmd.FieldH != nil {
			s.selectField(*cmd.FieldH)
		}
	case pbCmdStartSweep:
		if s.phase == pbPhaseIdle {
			if cmd.Curve != nil {
				s.selectCurve(*cmd.Curve)
			} else if cmd.FieldH != nil {
				s.selectField(*cmd.FieldH)
			}
			if cmd.Mode == pbModeDiscrete {
				s.mode = pbModeDiscrete
			} else {
				s.mode = pbModeContinuous
			}
			s.startSweep()
		}
	case pbCmdStep:
		if s.phase == pbPhaseMeasuring && s.mode == pbModeDiscrete {
			s.stepDiscrete()
		}
	case pbCmdStop:
		if s.phase == pbPhaseCooling || s.phase == pbPhaseMeasuring {
			if s.registered > 0 {
				s.phase = pbPhaseCompleted
			} else {
				s.resetAll()
			}
		}
	case pbCmdReset:
		s.resetAll()
	default:
		return
	}
	s.lastAck = cmd.Seq
	s.ackDirty = true
}

func (s *ThermalSimulator) startSweep() {
	s.phase = pbPhaseCooling
	s.tempK = pbBathK
	s.elapsedS = 0
	s.coolS = 0
	s.registered = 0
	s.pending = nil
}

func (s *ThermalSimulator) register(idx int) {
	t := pbGridT(idx)
	m := s.measureAt(t)
	s.pending = append(s.pending, pbPoint{
		Index:             idx,
		Curve:             s.curve,
		TemperatureK:      t,
		IsSuperconducting: m.sc,
		FieldH:            s.fieldH,
		PowerMW:           m.powerMW,
		VoltageV:          m.voltageV,
		CurrentMA:         m.currentMA,
		DeltaTK:           m.deltaTK,
		ThermocoupleUV:    m.thermocoupleUV,
		LambdaWmK:         m.lambda,
	})
	s.registered = idx + 1
	if s.registered >= pbSweepPoints {
		s.registered = pbSweepPoints
		s.tempK = pbGridT(pbSweepPoints - 1)
		s.phase = pbPhaseCompleted
	}
}

func (s *ThermalSimulator) stepDiscrete() {
	if s.registered >= pbSweepPoints {
		return
	}
	idx := s.registered
	s.tempK = pbGridT(idx)
	s.register(idx)
}

func (s *ThermalSimulator) Tick(dt float64) (any, bool) {
	s.tickCount++
	if !(dt > 0) || math.IsInf(dt, 0) {
		dt = 0
	}
	prevPhase := s.phase

	switch s.phase {
	case pbPhaseCooling:
		s.elapsedS += dt
		s.coolS += dt
		p := math.Min(1, s.coolS/pbCooldownS)
		eased := p * p * (3 - 2*p)
		s.tempK = pbBathK + (pbSweepStartK-pbBathK)*eased
		if p >= 1 {
			s.tempK = pbSweepStartK
			s.phase = pbPhaseMeasuring
			s.register(0)
		}
	case pbPhaseMeasuring:
		s.elapsedS += dt
		if s.mode == pbModeContinuous {
			s.tempK += pbSweepRateKPS * dt
			for s.phase == pbPhaseMeasuring && s.registered < pbSweepPoints &&
				pbGridT(s.registered) <= s.tempK+pbGridEpsK {
				s.register(s.registered)
			}
		}
	}

	divisor := pbIdleDivisor
	if s.phase != pbPhaseIdle {
		divisor = pbActiveDivisor
	}
	send := len(s.pending) > 0 || s.phase != prevPhase || s.tickCount%divisor == 0
	if send {
		return s.envelope(s.takePending()), true
	}
	return s.envelope(nil), false
}

func (s *ThermalSimulator) takePending() []pbPoint {
	p := s.pending
	s.pending = nil
	return p
}

type pbMeasurement struct {
	sc             bool
	lambda         float64
	deltaTK        float64
	powerMW        float64
	voltageV       float64
	currentMA      float64
	thermocoupleUV float64
}

func (s *ThermalSimulator) measureAt(tK float64) pbMeasurement {
	lambda, sc := pbLambdaAt(tK, s.fieldH)
	m := pbMeasurement{sc: sc, lambda: lambda}
	if !(tK > 0) || !(lambda > 0) {
		m.lambda = 0
		return m
	}
	m.deltaTK = pbDeltaFraction(tK) * tK
	powerW := lambda * m.deltaTK * sampleAreaM2 / tapGapM
	m.powerMW = powerW * 1e3
	v := math.Sqrt(powerW * pbHeaterOhm)
	m.voltageV = v
	m.currentMA = v / pbHeaterOhm * 1e3
	m.thermocoupleUV = m.deltaTK * thermocoupleSeebeckUVPerK
	return m
}

func pbThermometerOhm(tK float64) float64 { return 120 + 880/(math.Max(tK, 0)+0.6) }

func (s *ThermalSimulator) envelope(points []pbPoint) pbEnvelope {
	f := pbFrame{
		Ack:              s.lastAck,
		Phase:            s.phase,
		Mode:             s.mode,
		Curve:            s.curve,
		FieldH:           s.fieldH,
		SolenoidCurrentA: s.fieldH / solenoidOePerAmp,
		TemperatureK:     s.tempK,
		Timestamp:        s.elapsedS,
		ThermometerOhm:   pbThermometerOhm(s.tempK),
		Registered:       s.registered,
		Points:           points,
	}
	f.IsSuperconducting = s.phase != pbPhaseIdle && pbIsSuperconducting(s.tempK, s.fieldH)

	switch s.phase {
	case pbPhaseCooling:
		f.CooldownProgress = math.Min(1, s.coolS/pbCooldownS)
	case pbPhaseMeasuring, pbPhaseCompleted:
		f.CooldownProgress = 1
		m := s.measureAt(s.tempK)
		f.LambdaWmK = m.lambda
		f.DeltaTK = m.deltaTK
		f.ThermocoupleUV = m.thermocoupleUV
		f.GradientPowerMW = m.powerMW
		f.GradientVoltageV = m.voltageV
		f.GradientCurrentMA = m.currentMA
		if s.phase == pbPhaseMeasuring {
			bp := pbBreakawayMWPK * s.tempK
			bv := math.Sqrt(bp * 1e-3 * pbBreakawayOhm)
			f.BreakawayPowerMW = bp
			f.BreakawayVoltageV = bv
			f.BreakawayCurrentMA = bv / pbBreakawayOhm * 1e3
		}
	}
	return pbEnvelope{Type: pbEvtState, Payload: f}
}

func pbBuildCurveData() pbCurveData {
	d := pbCurveData{
		TemperatureK: make([]float64, pbDatasetPoints),
		LambdaSC:     make([]float64, pbDatasetPoints),
		LambdaN:      make([]float64, pbDatasetPoints),
	}
	for i := 0; i < pbDatasetPoints; i++ {
		d.TemperatureK[i] = pbGridT(i)
		d.LambdaSC[i] = pbLambdaSCTable[i]
		d.LambdaN[i] = pbLambdaNTable[i]
	}
	return d
}
