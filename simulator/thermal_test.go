package simulator

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func pbSend(sim *ThermalSimulator, seq int64, typ string, payload string) {
	raw := `{"type":"` + typ + `","payload":` + payload + `,"seq":` + strings.TrimSpace(strings.Repeat(" ", 0)) + pbItoa(seq) + `}`
	sim.HandleMessage(typ, json.RawMessage(raw))
}

func pbItoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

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

// Dataset knots must be reproduced exactly; blue/orange branches as in the benchmark.
func TestPbThermalDatasetKnots(t *testing.T) {
	for i := 0; i < pbDatasetPoints; i++ {
		x := float64(i) * 0.1
		if got := pbLambdaSC(x); got != pbLambdaSCTable[i] {
			t.Fatalf("SC knot %d: %v != %v", i, got, pbLambdaSCTable[i])
		}
		if got := pbLambdaN(x); got != pbLambdaNTable[i] {
			t.Fatalf("N knot %d: %v != %v", i, got, pbLambdaNTable[i])
		}
	}
	for _, c := range []struct{ t, sc, n float64 }{{2.8, 120.34, 17.84}, {4.5, 61.40, 67.18}, {4.6, 62.00, 62.00}, {9.9, 13.81, 13.81}, {1.0, 63.22, 0.95}} {
		if pbLambdaSC(c.t) != c.sc || pbLambdaN(c.t) != c.n {
			t.Fatalf("T=%v: got %v / %v", c.t, pbLambdaSC(c.t), pbLambdaN(c.t))
		}
	}
}

// Interpolation stays within the neighbouring knots (monotone cubic, no overshoot).
func TestPbThermalInterpolationBounded(t *testing.T) {
	for i := 0; i < pbDatasetPoints-1; i++ {
		for _, f := range []float64{0.13, 0.5, 0.87} {
			x := (float64(i) + f) * 0.1
			for _, c := range []struct {
				v      float64
				a, b   float64
				branch string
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
	if !pbIsSuperconducting(2, 0) || !pbIsSuperconducting(7.1, 0) || pbIsSuperconducting(7.2, 0) {
		t.Fatal("H=0 state wrong")
	}
	if pbIsSuperconducting(2, 350) {
		t.Fatal("350 Oe > Hc0 must be normal everywhere")
	}
	// H = 200 Oe: Hc(T)=200 at T = Tc*sqrt(1-200/306)
	tStar := pbTcK * math.Sqrt(1-200.0/hc0Oe)
	if !pbIsSuperconducting(tStar-0.01, 200) || pbIsSuperconducting(tStar+0.01, 200) {
		t.Fatalf("transition at %v wrong", tStar)
	}
}

// Geilikman-Kresin ratio: ->1 at Tc, ->0 at T->0, monotone increasing.
func TestPbThermalGeilikmanKresin(t *testing.T) {
	if r := geilikmanKresinRatio(7.2, 7.2); r != 1 {
		t.Fatalf("ratio(Tc) = %v", r)
	}
	if r := geilikmanKresinRatio(0.2, 7.2); r > 1e-6 {
		t.Fatalf("ratio(0.2K) = %v", r)
	}
	prev := 0.0
	for T := 0.3; T < 7.19; T += 0.1 {
		r := geilikmanKresinRatio(T, 7.2)
		if r < prev-1e-9 || r < 0 || r > 1 {
			t.Fatalf("ratio not monotone in [0,1] at %v: %v (prev %v)", T, r, prev)
		}
		prev = r
	}
	if r := geilikmanKresinRatio(7.1, 7.2); r < 0.5 {
		t.Fatalf("ratio just below Tc should be close to 1, got %v", r)
	}
}

func TestPbThermalComponents(t *testing.T) {
	for T := 1.0; T <= 9.9; T += 0.1 {
		for _, sc := range []bool{false, true} {
			le, lp, rho := pbComponents(T, sc)
			total := pbLambdaN(T)
			if sc {
				total = pbLambdaSC(T)
			}
			if le < 0 || lp < 0 || rho <= 0 {
				t.Fatalf("negative component at %v", T)
			}
			if math.Abs(le+lp-total) > 1e-9 && lp > 0 {
				t.Fatalf("le+lp != total at %v", T)
			}
			// Wiedemann-Franz identity for the normal channel
			if !sc && math.Abs(lorenzNumber*T/rho-total) > 1e-6*total {
				t.Fatalf("WF violated at %v", T)
			}
		}
	}
}

// Full sweep through the same entry points main.go uses.
func pbRunSweep(t *testing.T, curve int, mode string) (*ThermalSimulator, []pbPoint, []pbFrame) {
	sim := NewThermalSimulator().(*ThermalSimulator)
	pbSend(sim, 1, "CMD_SET_CURVE", `{"curve":`+pbItoa(int64(curve))+`}`)
	if f, ok := sim.FlushCommands(); !ok || pbFrameOf(t, f).Ack != 1 || pbFrameOf(t, f).Curve != curve {
		t.Fatalf("flush after SET_CURVE: ok=%v", ok)
	}
	pbSend(sim, 2, "CMD_START_SWEEP", `{"curve":`+pbItoa(int64(curve))+`,"mode":"`+mode+`","fieldH":`+pbItoa(int64(pbFieldForCurve(curve)))+`}`)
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
	// last Tick completed the run; its frame was flushed in the loop above
	return sim, pts, frames
}

func TestPbThermalSweepAllCurves(t *testing.T) {
	for curve := 1; curve <= len(pbFieldOptions); curve++ {
		for _, mode := range []string{pbModeContinuous, pbModeDiscrete} {
			_, pts, frames := pbRunSweep(t, curve, mode)
			// the completing tick may not have been "sent"; collect leftovers
			if len(pts) != pbSweepPoints {
				t.Fatalf("curve %d %s: %d points", curve, mode, len(pts))
			}
			H := pbFieldForCurve(curve)
			for i, p := range pts {
				if p.Index != i || p.Curve != curve {
					t.Fatalf("index/curve mismatch at %d: %+v", i, p)
				}
				wantT := 1.0 + 0.1*float64(i)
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
				// students' formula: lambda = P*l/(dT*S)
				back := (p.PowerMW * 1e-3) * tapGapM / (p.DeltaTK * sampleAreaM2)
				if math.Abs(back-want) > 1e-9*want {
					t.Fatalf("P*l/(dT*S) = %v want %v", back, want)
				}
				// P = U*I
				if math.Abs(p.VoltageV*p.CurrentMA*1e-3*1e3-p.PowerMW) > 1e-9*p.PowerMW {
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
	pbSend(sim, 7, "CMD_SET_FIELD", `{"fieldH":240}`)
	v, ok := sim.FlushCommands()
	f := pbFrameOf(t, v)
	if !ok || f.Ack != 7 || f.FieldH != 240 || f.Curve != 3 || math.Abs(f.SolenoidCurrentA-240.0/650.0) > 1e-12 {
		t.Fatalf("bad frame after SET_FIELD: %+v", f)
	}
	// STEP in idle does nothing but is acked
	pbSend(sim, 8, "CMD_STEP", `{}`)
	v, _ = sim.FlushCommands()
	if pbFrameOf(t, v).Registered != 0 || pbFrameOf(t, v).Ack != 8 {
		t.Fatal("STEP in idle must be ignored")
	}
	// field cannot change mid-sweep
	pbSend(sim, 9, "CMD_START_SWEEP", `{"curve":3,"mode":"continuous","fieldH":240}`)
	sim.FlushCommands()
	pbSend(sim, 10, "CMD_SET_FIELD", `{"fieldH":0}`)
	v, _ = sim.FlushCommands()
	if pbFrameOf(t, v).FieldH != 240 || pbFrameOf(t, v).Phase != pbPhaseCooling {
		t.Fatalf("field changed during cooling: %+v", pbFrameOf(t, v))
	}
	// cooldown: temperature falls monotonically 4.2 -> 1.0, nothing registered before
	last := 99.0
	for sim.phase == pbPhaseCooling {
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
	if sim.phase != pbPhaseMeasuring || sim.registered != 1 || math.Abs(sim.tempK-1.0) > 1e-12 {
		t.Fatalf("after cooldown: phase=%s registered=%d T=%v", sim.phase, sim.registered, sim.tempK)
	}
	// RESET returns to idle at bath temperature, field retained
	pbSend(sim, 11, "CMD_RESET", `{}`)
	v, _ = sim.FlushCommands()
	f = pbFrameOf(t, v)
	if f.Phase != pbPhaseIdle || f.TemperatureK != pbBathK || f.FieldH != 240 || f.GradientPowerMW != 0 || f.Registered != 0 {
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
	for _, k := range []string{"ack", "phase", "mode", "curve", "fieldH", "solenoidCurrentA", "temperatureK", "cooldownProgress", "timestamp", "isSuperconducting", "gradientPowerMW", "deltaTK", "thermocoupleUV", "lambdaWmK", "registered"} {
		if _, ok := pl[k]; !ok {
			t.Fatalf("frame missing %q", k)
		}
	}
}
