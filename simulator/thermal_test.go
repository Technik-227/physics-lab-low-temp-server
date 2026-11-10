package simulator

import (
	"encoding/json"
	"math"
	"strconv"
	"testing"
)

func pbSend(sim *ThermalSimulator, seq int64, typ string, payload string) {
	raw := `{"type":"` + typ + `","payload":` + payload + `,"seq":` + strconv.FormatInt(seq, 10) + `}`
	sim.HandleMessage(typ, json.RawMessage(raw))
}

func pbFrameOf(t *testing.T, v any) pbFrame {
	t.Helper()
	env, ok := v.(pbEnvelope)
	if !ok {
		t.Fatalf("unexpected envelope type %T", v)
	}
	if env.Type != "STATE" {
		t.Fatalf("type = %q", env.Type)
	}
	return env.Payload.(pbFrame)
}

// Exactly two curves, wired to the two conditions.
func TestPbThermalTwoCurvesOnly(t *testing.T) {
	if len(pbFieldOptions) != 2 {
		t.Fatalf("expected exactly 2 curves, got %d", len(pbFieldOptions))
	}
	if pbCurveForField(pbFieldForCurve(1)) != 1 || pbCurveForField(pbFieldForCurve(2)) != 2 {
		t.Fatal("curve <-> field mapping is not a bijection")
	}
	if pbFieldForCurve(1) <= hc0Oe {
		t.Fatal("curve 1 (normal) needs a field above Hc0")
	}
	if pbFieldForCurve(2) != 0 {
		t.Fatal("curve 2 (superconducting) is measured in zero field")
	}
	sim := NewThermalSimulator().(*ThermalSimulator)
	pbSend(sim, 1, "CMD_SET_CURVE", `{"curve":3}`)
	if sim.curve != 1 {
		t.Fatalf("curve 3 must be rejected, curve = %d", sim.curve)
	}
}

// Both curves start strictly at (0 K, 0 W/(m*K)).
func TestPbThermalOrigin(t *testing.T) {
	if pbLambdaNTable[0] != 0 || pbLambdaSCTable[0] != 0 {
		t.Fatal("table origin must be 0")
	}
	if pbGridT(0) != 0 {
		t.Fatalf("grid starts at %v", pbGridT(0))
	}
	for _, T := range []float64{0, -1, 1e-15, math.NaN()} {
		if pbLambdaN(T) != 0 || pbLambdaSC(T) != 0 {
			t.Fatalf("lambda(%v) = %v / %v, want 0", T, pbLambdaN(T), pbLambdaSC(T))
		}
	}
	// no division by zero or NaN anywhere on the sweep grid
	for i := 0; i < pbSweepPoints; i++ {
		for _, H := range []float64{pbFieldForCurve(1), pbFieldForCurve(2)} {
			l, _ := pbLambdaAt(pbGridT(i), H)
			if math.IsNaN(l) || math.IsInf(l, 0) || l < 0 {
				t.Fatalf("bad lambda at index %d: %v", i, l)
			}
		}
	}
}

// Shape of the reference graph.
func TestPbThermalReferenceShape(t *testing.T) {
	// normal curve: rises from 0, maximum 120-130 near 2.2 K, then falls monotonically
	peak, at := 0.0, -1
	for i, v := range pbLambdaNTable {
		if v > peak {
			peak, at = v, i
		}
	}
	if math.Abs(pbGridT(at)-2.2) > 0.1+1e-9 || peak < 120 || peak > 130 {
		t.Fatalf("normal peak %v at %v K", peak, pbGridT(at))
	}
	for i := 0; i < at; i++ {
		if pbLambdaNTable[i+1] < pbLambdaNTable[i] {
			t.Fatalf("normal curve not rising at %d", i)
		}
	}
	for i := at; i < pbDatasetPoints-1; i++ {
		if pbLambdaNTable[i+1] > pbLambdaNTable[i] {
			t.Fatalf("normal curve not falling at %d", i)
		}
	}
	mi := int(math.Round(pbMergeK / pbGridStepK))
	for i := 0; i < pbDatasetPoints; i++ {
		n, s := pbLambdaNTable[i], pbLambdaSCTable[i]
		switch {
		case i < mi && !(s <= n):
			t.Fatalf("K_s must stay below K_n before the merge (index %d)", i)
		case i >= mi && s != n:
			t.Fatalf("curves must coincide from %v K on (index %d: %v vs %v)", pbMergeK, i, s, n)
		}
	}
	if pbLambdaSCTable[10] > 5 { // 1 K: "stays near zero at very low T"
		t.Fatalf("K_s(1 K) = %v is not near zero", pbLambdaSCTable[10])
	}
	for i := 0; i < mi; i++ {
		if pbLambdaSCTable[i+1] < pbLambdaSCTable[i] {
			t.Fatalf("K_s must rise up to the merge point (index %d)", i)
		}
	}
	// no offset / cutoff at 1 K: the samples around 1 K are on the smooth curve
	if d := pbLambdaNTable[11] - pbLambdaNTable[9]; d < 10 {
		t.Fatalf("normal curve is flat around 1 K (%v)", d)
	}
}

// Dataset knots must be reproduced exactly.
func TestPbThermalDatasetKnots(t *testing.T) {
	for i := 0; i < pbDatasetPoints; i++ {
		x := pbGridT(i)
		if got := pbLambdaSC(x); got != pbLambdaSCTable[i] {
			t.Fatalf("SC knot %d: %v != %v", i, got, pbLambdaSCTable[i])
		}
		if got := pbLambdaN(x); got != pbLambdaNTable[i] {
			t.Fatalf("N knot %d: %v != %v", i, got, pbLambdaNTable[i])
		}
	}
	if pbLambdaN(9.95) != pbLambdaNTable[pbDatasetPoints-1] || pbLambdaN(50) != pbLambdaNTable[pbDatasetPoints-1] {
		t.Fatal("values above the grid must clamp to the last knot")
	}
}

// Interpolation stays within the neighbouring knots (monotone cubic, no overshoot).
func TestPbThermalInterpolationBounded(t *testing.T) {
	for i := 0; i < pbDatasetPoints-1; i++ {
		for _, f := range []float64{0.13, 0.5, 0.87} {
			x := (float64(i) + f) * pbGridStepK
			for _, c := range []struct {
				v, a, b float64
				branch  string
			}{
				{pbLambdaSC(x), pbLambdaSCTable[i], pbLambdaSCTable[i+1], "SC"},
				{pbLambdaN(x), pbLambdaNTable[i], pbLambdaNTable[i+1], "N"},
			} {
				lo, hi := math.Min(c.a, c.b)-1e-9, math.Max(c.a, c.b)+1e-9
				if c.v < lo || c.v > hi {
					t.Fatalf("%s overshoot at T=%v: %v not in [%v,%v]", c.branch, x, c.v, lo, hi)
				}
			}
		}
	}
}

func TestPbThermalStateLogic(t *testing.T) {
	if !pbIsSuperconducting(0, 0) || !pbIsSuperconducting(2, 0) || !pbIsSuperconducting(7.1, 0) || pbIsSuperconducting(7.2, 0) {
		t.Fatal("H=0 state wrong")
	}
	if pbIsSuperconducting(0, pbFieldForCurve(1)) || pbIsSuperconducting(2, pbFieldForCurve(1)) {
		t.Fatal("curve 1 field must be normal everywhere")
	}
	tStar := pbTcK * math.Sqrt(1-200.0/hc0Oe)
	if !pbIsSuperconducting(tStar-0.01, 200) || pbIsSuperconducting(tStar+0.01, 200) {
		t.Fatalf("transition at %v wrong", tStar)
	}
}

// Full sweep through the same entry points main.go uses.
func pbRunSweep(t *testing.T, curve int, mode string) (*ThermalSimulator, []pbPoint, []pbFrame) {
	t.Helper()
	sim := NewThermalSimulator().(*ThermalSimulator)
	pbSend(sim, 1, "CMD_SET_CURVE", `{"curve":`+strconv.Itoa(curve)+`}`)
	if f, ok := sim.FlushCommands(); !ok || pbFrameOf(t, f).Ack != 1 || pbFrameOf(t, f).Curve != curve {
		t.Fatalf("flush after SET_CURVE: ok=%v", ok)
	}
	pbSend(sim, 2, "CMD_START_SWEEP", `{"curve":`+strconv.Itoa(curve)+`,"mode":"`+mode+`","fieldH":`+strconv.FormatFloat(pbFieldForCurve(curve), 'f', -1, 64)+`}`)
	sim.FlushCommands()

	var pts []pbPoint
	var frames []pbFrame
	steps := 0
	for i := 0; i < 60*120 && sim.phase != pbPhaseCompleted; i++ {
		v, send := sim.Tick(1.0 / 60)
		if send {
			f := pbFrameOf(t, v)
			frames = append(frames, f)
			pts = append(pts, f.Points...)
		}
		if mode == pbModeDiscrete && sim.phase == pbPhaseMeasuring {
			pbSend(sim, int64(10+steps), "CMD_STEP", `{}`)
			steps++
			if f, ok := sim.FlushCommands(); ok {
				fr := pbFrameOf(t, f)
				frames = append(frames, fr)
				pts = append(pts, fr.Points...)
			}
		}
	}
	if sim.phase != pbPhaseCompleted {
		t.Fatalf("sweep did not complete (phase %s, registered %d)", sim.phase, sim.registered)
	}
	return sim, pts, frames
}

func TestPbThermalSweepBothCurves(t *testing.T) {
	for curve := 1; curve <= len(pbFieldOptions); curve++ {
		for _, mode := range []string{pbModeContinuous, pbModeDiscrete} {
			_, pts, frames := pbRunSweep(t, curve, mode)
			if len(pts) != pbSweepPoints {
				t.Fatalf("curve %d %s: %d points", curve, mode, len(pts))
			}
			H := pbFieldForCurve(curve)
			for i, p := range pts {
				if p.Index != i || p.Curve != curve {
					t.Fatalf("index/curve mismatch at %d: %+v", i, p)
				}
				wantT := float64(i) * pbGridStepK
				if math.Abs(p.TemperatureK-wantT) > 1e-9 {
					t.Fatalf("T[%d] = %v want %v", i, p.TemperatureK, wantT)
				}
				sc := pbIsSuperconducting(p.TemperatureK, H)
				want := pbLambdaN(p.TemperatureK)
				if sc {
					want = pbLambdaSC(p.TemperatureK)
				}
				if p.IsSuperconducting != sc || math.Abs(p.LambdaWmK-want) > 1e-12 {
					t.Fatalf("curve %d T=%v lambda %v want %v", curve, p.TemperatureK, p.LambdaWmK, want)
				}
				if i == 0 { // the origin: (0 K, 0 W/(m*K)), heater off
					if p.TemperatureK != 0 || p.LambdaWmK != 0 || p.PowerMW != 0 || p.DeltaTK != 0 || p.ThermocoupleUV != 0 || p.VoltageV != 0 || p.CurrentMA != 0 {
						t.Fatalf("curve %d: origin point not all zero: %+v", curve, p)
					}
					continue
				}
				// students' formula: lambda = P*l/(dT*S)
				back := (p.PowerMW * 1e-3) * tapGapM / (p.DeltaTK * sampleAreaM2)
				if math.Abs(back-want) > 1e-9*want {
					t.Fatalf("P*l/(dT*S) = %v want %v", back, want)
				}
				if math.Abs(p.VoltageV*p.CurrentMA-p.PowerMW) > 1e-9*p.PowerMW { // V * mA = mW
					t.Fatalf("P != U*I at %d", i)
				}
				if math.Abs(p.ThermocoupleUV-p.DeltaTK*thermocoupleSeebeckUVPerK) > 1e-12 {
					t.Fatal("thermocouple voltage mismatch")
				}
				if f := p.DeltaTK / p.TemperatureK; f < 0.03-1e-9 || f > 0.07+1e-9 {
					t.Fatalf("dT/T = %v outside window", f)
				}
			}
			// no premature registration: a point never appears before the sweep reaches its T
			for _, f := range frames {
				for _, p := range f.Points {
					if mode == pbModeContinuous && f.Phase == pbPhaseMeasuring && p.TemperatureK > f.TemperatureK+1e-9 {
						t.Fatalf("premature point T=%v while thermometer %v", p.TemperatureK, f.TemperatureK)
					}
				}
				if f.Registered > pbSweepPoints {
					t.Fatal("registered overflow")
				}
			}
		}
	}
}

func TestPbThermalAckAndGuards(t *testing.T) {
	sim := NewThermalSimulator().(*ThermalSimulator)

	// default: curve 1 (normal), field above Hc0
	if sim.curve != 1 || sim.fieldH != pbFieldForCurve(1) {
		t.Fatalf("bad defaults: curve %d field %v", sim.curve, sim.fieldH)
	}

	// any field snaps to the nearest of the two settings
	pbSend(sim, 7, "CMD_SET_FIELD", `{"fieldH":100}`)
	v, ok := sim.FlushCommands()
	f := pbFrameOf(t, v)
	if !ok || f.Ack != 7 || f.FieldH != 0 || f.Curve != 2 || f.SolenoidCurrentA != 0 {
		t.Fatalf("bad frame after SET_FIELD: %+v", f)
	}
	pbSend(sim, 8, "CMD_SET_FIELD", `{"fieldH":240}`)
	v, _ = sim.FlushCommands()
	f = pbFrameOf(t, v)
	if f.Curve != 1 || f.FieldH != pbFieldForCurve(1) || math.Abs(f.SolenoidCurrentA-pbFieldForCurve(1)/solenoidOePerAmp) > 1e-12 {
		t.Fatalf("bad frame after SET_FIELD 240: %+v", f)
	}

	// STEP in idle does nothing but is acked
	pbSend(sim, 9, "CMD_STEP", `{}`)
	v, _ = sim.FlushCommands()
	if pbFrameOf(t, v).Registered != 0 || pbFrameOf(t, v).Ack != 9 {
		t.Fatal("STEP in idle must be ignored")
	}

	// field cannot change mid-sweep
	pbSend(sim, 10, "CMD_START_SWEEP", `{"curve":2,"mode":"continuous","fieldH":0}`)
	sim.FlushCommands()
	pbSend(sim, 11, "CMD_SET_FIELD", `{"fieldH":350}`)
	v, _ = sim.FlushCommands()
	if pbFrameOf(t, v).FieldH != 0 || pbFrameOf(t, v).Curve != 2 || pbFrameOf(t, v).Phase != pbPhaseCooling {
		t.Fatalf("field changed during cooling: %+v", pbFrameOf(t, v))
	}

	// cooldown: temperature falls monotonically from 4.2 K to 0 K, nothing registered before
	last := 99.0
	for i := 0; i < 60*60 && sim.phase == pbPhaseCooling; i++ {
		v, _ := sim.Tick(1.0 / 60)
		f := pbFrameOf(t, v)
		if f.TemperatureK > last+1e-12 {
			t.Fatal("cooldown not monotone")
		}
		last = f.TemperatureK
		if sim.phase == pbPhaseCooling && f.Registered != 0 {
			t.Fatal("points registered during cooling")
		}
	}
	if sim.phase != pbPhaseMeasuring || sim.registered != 1 || sim.tempK != 0 {
		t.Fatalf("after cooldown: phase=%s registered=%d T=%v", sim.phase, sim.registered, sim.tempK)
	}

	// RESET returns to idle at bath temperature, field retained
	pbSend(sim, 12, "CMD_RESET", `{}`)
	v, _ = sim.FlushCommands()
	f = pbFrameOf(t, v)
	if f.Phase != pbPhaseIdle || f.TemperatureK != pbBathK || f.FieldH != 0 || f.Curve != 2 || f.GradientPowerMW != 0 || f.Registered != 0 {
		t.Fatalf("bad reset frame: %+v", f)
	}
}

func TestPbThermalJSONShapeAndCurveEvent(t *testing.T) {
	sim := NewThermalSimulator().(*ThermalSimulator)
	pbSend(sim, 1, "CMD_GET_CURVE", `{}`)
	evs := sim.DrainEvents()
	if len(evs) != 1 {
		t.Fatalf("events = %d", len(evs))
	}
	b, _ := json.Marshal(evs[0])
	var out struct {
		Type    string `json:"type"`
		Payload struct {
			T  []float64 `json:"temperatureK"`
			SC []float64 `json:"lambdaSC"`
			N  []float64 `json:"lambdaN"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Type != "CURVE_DATA" || len(out.Payload.T) != 100 {
		t.Fatalf("bad curve event: %v %s", err, b)
	}
	if out.Payload.T[0] != 0 || out.Payload.SC[0] != 0 || out.Payload.N[0] != 0 {
		t.Fatal("curve event must start at the origin")
	}
	for i := range out.Payload.T {
		if math.Abs(out.Payload.SC[i]-pbLambdaSCTable[i]) > 1e-4 || math.Abs(out.Payload.N[i]-pbLambdaNTable[i]) > 1e-4 {
			t.Fatalf("curve event differs from dataset at %d", i)
		}
	}
	v, _ := sim.Tick(1.0 / 60)
	fb, _ := json.Marshal(v)
	var raw map[string]any
	_ = json.Unmarshal(fb, &raw)
	pl := raw["payload"].(map[string]any)
	for _, k := range []string{"ack", "phase", "mode", "curve", "fieldH", "solenoidCurrentA", "temperatureK", "cooldownProgress", "timestamp", "isSuperconducting", "gradientPowerMW", "gradientVoltageV", "gradientCurrentMA", "breakawayPowerMW", "deltaTK", "thermocoupleUV", "thermometerOhm", "lambdaWmK", "registered"} {
		if _, ok := pl[k]; !ok {
			t.Fatalf("frame missing %q", k)
		}
	}
}
