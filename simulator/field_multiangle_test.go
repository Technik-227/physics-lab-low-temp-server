package simulator

import (
	"encoding/json"
	"math"
	"testing"
)

// Tests for multi-angle curves, message routing and parameter clamping of the
// field lab. Helper names carry the "fma" prefix so they cannot collide with
// the helpers of field_test.go.

func fmaNew(t *testing.T) *FieldSimulator {
	t.Helper()
	sim, ok := NewFieldSimulator().(*FieldSimulator)
	if !ok {
		t.Fatalf("NewFieldSimulator() is not a *FieldSimulator")
	}
	return sim
}

func fmaSend(sim *FieldSimulator, typ string, params map[string]any) {
	m := map[string]any{"type": typ}
	for k, v := range params {
		m[k] = v
	}
	raw, _ := json.Marshal(m)
	sim.HandleMessage(typ, raw)
}

func fmaRaw(sim *FieldSimulator, typ, rawJSON string) {
	sim.HandleMessage(typ, json.RawMessage(rawJSON))
}

func fmaMeasurements(t *testing.T, evs []any) []FieldMeasurement {
	t.Helper()
	var out []FieldMeasurement
	for _, e := range evs {
		if m, ok := e.(FieldMeasurement); ok {
			out = append(out, m)
		}
	}
	return out
}

func fmaErrors(evs []any) []FieldError {
	var out []FieldError
	for _, e := range evs {
		if m, ok := e.(FieldError); ok {
			out = append(out, m)
		}
	}
	return out
}

func fmaFrame(t *testing.T, sim *FieldSimulator, dt float64) FieldFrame {
	t.Helper()
	f, send := sim.Tick(dt)
	if !send {
		t.Fatalf("Tick did not send a frame")
	}
	return f.(FieldFrame)
}

func TestFieldLoadCurveEmitsDistinctCurvePerAngle(t *testing.T) {
	sim := fmaNew(t)
	fmaSend(sim, "CMD_LOAD_CURVE", map[string]any{
		"fieldOe": 15000, "anglesDeg": []float64{0, 30, 90}, "fromK": 95, "toK": 87,
	})
	if errs := fmaErrors(sim.events); len(errs) != 0 {
		t.Fatalf("unexpected errors: %+v", errs)
	}
	ms := fmaMeasurements(t, sim.DrainEvents())

	byAngle := map[float64][]FieldMeasurement{}
	for _, m := range ms {
		if m.Source != "curve" || m.FieldOe != 15000 {
			t.Fatalf("bad measurement %+v", m)
		}
		byAngle[m.AngleDeg] = append(byAngle[m.AngleDeg], m)
	}
	if len(byAngle) != 3 {
		t.Fatalf("want 3 curves, got %d", len(byAngle))
	}
	for a, curve := range byAngle {
		if len(curve) != 17 { // 95.0 .. 87.0 in 0.5 K steps
			t.Fatalf("alpha=%v: want 17 points, got %d", a, len(curve))
		}
		if curve[0].TemperatureK != 95 || curve[len(curve)-1].TemperatureK != 87 {
			t.Fatalf("alpha=%v: range %v..%v", a, curve[0].TemperatureK, curve[len(curve)-1].TemperatureK)
		}
	}

	rhoAt := func(a, tk float64) float64 {
		for _, m := range byAngle[a] {
			if math.Abs(m.TemperatureK-tk) < 1e-9 {
				return m.ResistivityuOhmCm
			}
		}
		t.Fatalf("no point at alpha=%v T=%v", a, tk)
		return 0
	}
	// Dataset: at 91 K the 90 deg curve is far above the 0 deg curve.
	if d := rhoAt(90, 91) - rhoAt(0, 91); d < 0.005 {
		t.Fatalf("alpha curves are not distinct at 91 K: delta=%v", d)
	}
	if !(rhoAt(0, 91) < rhoAt(30, 91) && rhoAt(30, 91) < rhoAt(90, 91)) {
		t.Fatalf("rho(91 K) should rise with alpha: %v %v %v", rhoAt(0, 91), rhoAt(30, 91), rhoAt(90, 91))
	}
	// Exact at tabulated conditions: rho(87 K) is superconducting for every alpha.
	for a := range byAngle {
		if !byAngle[a][len(byAngle[a])-1].IsSuperconducting {
			t.Fatalf("alpha=%v: 87 K must be superconducting", a)
		}
	}
}

func TestFieldLoadCurveLeavesLiveConditionsAlone(t *testing.T) {
	sim := fmaNew(t)
	fmaSend(sim, "SET_FIELD", map[string]any{"fieldOe": 5000, "angleDeg": 10})
	before := fmaFrame(t, sim, 0.016)

	fmaSend(sim, "LOAD_CURVE", map[string]any{"anglesDeg": []float64{45, 60}, "fieldOe": 15000})
	after := fmaFrame(t, sim, 0.016)

	if after.FieldOe != before.FieldOe || after.AngleDeg != before.AngleDeg || after.Phase != before.Phase {
		t.Fatalf("LOAD_CURVE changed live state: before=%+v after=%+v", before, after)
	}
	ms := fmaMeasurements(t, sim.DrainEvents())
	if len(ms) == 0 || ms[0].AngleDeg != 45 || ms[0].FieldOe != 15000 {
		t.Fatalf("curve not emitted with requested conditions: %+v", ms[:1])
	}
}

func TestFieldLoadCurveDefaultsToLiveConditionsAndSweepWindow(t *testing.T) {
	sim := fmaNew(t)
	fmaSend(sim, "SET_FIELD", map[string]any{"fieldOe": 15000, "angleDeg": 20})
	sim.DrainEvents()
	fmaSend(sim, "LOAD_CURVE", nil)
	ms := fmaMeasurements(t, sim.DrainEvents())
	if len(ms) != 101 { // 130.0 .. 80.0 in 0.5 K steps
		t.Fatalf("want 101 points, got %d", len(ms))
	}
	if ms[0].TemperatureK != 130 || ms[100].TemperatureK != 80 || ms[0].AngleDeg != 20 || ms[0].FieldOe != 15000 {
		t.Fatalf("defaults wrong: first=%+v last=%+v", ms[0], ms[100])
	}
}

func TestFieldLoadCurveGridEndsExactlyOnTarget(t *testing.T) {
	g := fieldTempGrid(90, 92.3, 0.5)
	if g[0] != 90 || g[len(g)-1] != 92.3 || len(g) != 6 {
		t.Fatalf("grid = %v", g)
	}
	if g := fieldTempGrid(92, 92, 0.5); len(g) != 1 || g[0] != 92 {
		t.Fatalf("degenerate grid = %v", g)
	}
	if g := fieldTempGrid(90, 88, 0.5); g[len(g)-1] != 88 || g[1] != 89.5 {
		t.Fatalf("descending grid = %v", g)
	}
}

func TestFieldLoadCurveValidationAndClamping(t *testing.T) {
	sim := fmaNew(t)

	many := make([]float64, fieldLoadMaxAngles+1)
	fmaSend(sim, "LOAD_CURVE", map[string]any{"anglesDeg": many})
	errs := fmaErrors(sim.DrainEvents())
	if len(errs) != 1 || errs[0].Code != FieldErrInvalidParam || errs[0].Cmd != "LOAD_CURVE" {
		t.Fatalf("want INVALID_PARAM, got %+v", errs)
	}

	fmaSend(sim, "LOAD_CURVE", map[string]any{
		"anglesDeg": []float64{200}, "fieldOe": 1e9, "fromK": 90, "toK": 89, "stepK": 0.0001,
	})
	ms := fmaMeasurements(t, sim.DrainEvents())
	if len(ms) != 5 { // step clamped up to 0.25 K: 90, 89.75, 89.5, 89.25, 89
		t.Fatalf("step not clamped: %d points", len(ms))
	}
	if ms[0].AngleDeg != 90 || ms[0].FieldOe != 15000 {
		t.Fatalf("conditions not clamped: %+v", ms[0])
	}

	fmaRaw(sim, "LOAD_CURVE", `{"type":"LOAD_CURVE","anglesDeg":"all"}`)
	errs = fmaErrors(sim.DrainEvents())
	if len(errs) != 1 || errs[0].Code != FieldErrInvalidParam {
		t.Fatalf("bad anglesDeg type: %+v", errs)
	}
}

func TestFieldLoadCurveRejectedWhileSweeping(t *testing.T) {
	sim := fmaNew(t)
	fmaSend(sim, "START_SWEEP", map[string]any{"fieldOe": 15000, "angleDeg": 30})
	sim.DrainEvents()
	fmaSend(sim, "LOAD_CURVE", nil)
	errs := fmaErrors(sim.DrainEvents())
	if len(errs) != 1 || errs[0].Code != FieldErrBusySweeping {
		t.Fatalf("want BUSY_SWEEPING, got %+v", errs)
	}
}

// runSweep drives a fast sweep to completion and returns its measurements.
func fmaRunSweep(t *testing.T, sim *FieldSimulator, params map[string]any) []FieldMeasurement {
	t.Helper()
	fmaSend(sim, "START_SWEEP", params)
	ms := fmaMeasurements(t, sim.DrainEvents())
	for i := 0; i < 20000; i++ {
		f := fmaFrame(t, sim, 0.05)
		ms = append(ms, fmaMeasurements(t, sim.DrainEvents())...)
		if f.Phase == fieldPhaseIdle {
			return ms
		}
	}
	t.Fatalf("sweep did not finish")
	return nil
}

func TestFieldSweepsAtDifferentAnglesKeepTheirAngleAndDiffer(t *testing.T) {
	sim := fmaNew(t)
	common := func(angle float64) map[string]any {
		return map[string]any{"fieldOe": 15000, "angleDeg": angle, "fromK": 93, "toK": 88, "rateKmin": 60}
	}
	a0 := fmaRunSweep(t, sim, common(0))
	a90 := fmaRunSweep(t, sim, common(90))

	for _, m := range a0 {
		if m.AngleDeg != 0 || m.FieldOe != 15000 || m.Source != "sweep" {
			t.Fatalf("alpha=0 sweep produced %+v", m)
		}
	}
	for _, m := range a90 {
		if m.AngleDeg != 90 || m.FieldOe != 15000 {
			t.Fatalf("alpha=90 sweep produced %+v", m)
		}
	}
	if len(a0) != 11 || len(a90) != 11 { // 93.0 .. 88.0 in 0.5 K steps
		t.Fatalf("points: %d / %d", len(a0), len(a90))
	}
	// same temperature grid, different rho in the transition region (91 K = index 4)
	if a0[4].TemperatureK != 91 || a90[4].TemperatureK != 91 {
		t.Fatalf("grid mismatch: %v %v", a0[4].TemperatureK, a90[4].TemperatureK)
	}
	if a90[4].ResistivityuOhmCm-a0[4].ResistivityuOhmCm < 0.005 {
		t.Fatalf("curves not distinct: %v vs %v", a0[4].ResistivityuOhmCm, a90[4].ResistivityuOhmCm)
	}
	// seq keeps counting across sweeps of one connection
	if a90[0].Seq != a0[len(a0)-1].Seq+1 {
		t.Fatalf("seq not continuous: %d -> %d", a0[len(a0)-1].Seq, a90[0].Seq)
	}
}

func TestFieldRoutingVariants(t *testing.T) {
	cases := []struct {
		name, typ, raw string
	}{
		{"cmd prefix", "CMD_SET_FIELD", `{"type":"CMD_SET_FIELD","fieldOe":4000,"angleDeg":12}`},
		{"no prefix", "SET_FIELD", `{"type":"SET_FIELD","fieldOe":4000,"angleDeg":12}`},
		{"lower case", "cmd_set_field", `{"type":"cmd_set_field","fieldOe":4000,"angleDeg":12}`},
		{"alias", "CMD_SET_MAGNETIC_FIELD", `{"type":"CMD_SET_MAGNETIC_FIELD","fieldOe":4000,"angleDeg":12}`},
		{"nested payload", "CMD_SET_FIELD", `{"type":"CMD_SET_FIELD","payload":{"fieldOe":4000,"angleDeg":12}}`},
		{"payload wins", "CMD_SET_FIELD", `{"type":"CMD_SET_FIELD","fieldOe":1,"angleDeg":1,"payload":{"fieldOe":4000,"angleDeg":12}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sim := fmaNew(t)
			fmaRaw(sim, c.typ, c.raw)
			if errs := fmaErrors(sim.DrainEvents()); len(errs) != 0 {
				t.Fatalf("errors: %+v", errs)
			}
			f := fmaFrame(t, sim, 0.016)
			if f.FieldOe != 4000 || f.AngleDeg != 12 || f.Phase != fieldPhaseManual {
				t.Fatalf("frame = %+v", f)
			}
		})
	}
}

func TestFieldParameterClamping(t *testing.T) {
	sim := fmaNew(t)
	fmaSend(sim, "SET_FIELD", map[string]any{"fieldOe": 1e9, "angleDeg": -5})
	if f := fmaFrame(t, sim, 0.016); f.FieldOe != 15000 || f.AngleDeg != 0 {
		t.Fatalf("field/angle not clamped: %+v", f)
	}
	fmaSend(sim, "SET_FIELD", map[string]any{"fieldOe": -50, "angleDeg": 400})
	if f := fmaFrame(t, sim, 0.016); f.FieldOe != 0 || f.AngleDeg != 90 {
		t.Fatalf("field/angle not clamped: %+v", f)
	}
	fmaSend(sim, "SET_TEMPERATURE", map[string]any{"targetTK": 500})
	if f := fmaFrame(t, sim, 0.016); f.TemperatureK != 140 {
		t.Fatalf("T not clamped high: %+v", f)
	}
	fmaSend(sim, "SET_TEMPERATURE", map[string]any{"targetTK": 10})
	if f := fmaFrame(t, sim, 0.016); f.TemperatureK != 80 {
		t.Fatalf("T not clamped low: %+v", f)
	}
	fmaSend(sim, "START_SWEEP", map[string]any{"rateKmin": 1e6, "fromK": 500, "toK": -3})
	if sim.sweepRateKmin != fieldMaxSweepRate || sim.sweepFromK != 140 || sim.sweepToK != 80 {
		t.Fatalf("sweep params not clamped: rate=%v from=%v to=%v", sim.sweepRateKmin, sim.sweepFromK, sim.sweepToK)
	}
	fmaSend(sim, "STOP", nil)
	fmaSend(sim, "START_SWEEP", map[string]any{"rateKmin": 0.0001})
	if sim.sweepRateKmin != fieldMinSweepRate {
		t.Fatalf("rate floor: %v", sim.sweepRateKmin)
	}
}

func TestFieldErrorEvents(t *testing.T) {
	sim := fmaNew(t)
	fmaSend(sim, "CMD_DANCE", nil)
	fmaSend(sim, "SET_ANGLE", nil)
	fmaRaw(sim, "SET_FIELD", `{"type":"SET_FIELD","fieldOe":"5000"}`)
	got := fmaErrors(sim.DrainEvents())
	want := []string{FieldErrUnknownCommand, FieldErrMissingParam, FieldErrInvalidParam}
	if len(got) != len(want) {
		t.Fatalf("errors: %+v", got)
	}
	for i := range want {
		if got[i].Code != want[i] || got[i].Type != "ERROR" {
			t.Fatalf("error %d = %+v, want code %s", i, got[i], want[i])
		}
	}
	if got[0].Cmd != "DANCE" || got[1].Cmd != "SET_ANGLE" {
		t.Fatalf("cmd field not normalised: %+v", got)
	}

	// conditions are frozen during a sweep
	fmaSend(sim, "START_SWEEP", nil)
	sim.DrainEvents()
	fmaSend(sim, "SET_ANGLE", map[string]any{"angleDeg": 5})
	fmaSend(sim, "SET_TEMPERATURE", map[string]any{"targetTK": 100})
	busy := fmaErrors(sim.DrainEvents())
	if len(busy) != 2 || busy[0].Code != FieldErrBusySweeping || busy[1].Code != FieldErrBusySweeping {
		t.Fatalf("busy errors: %+v", busy)
	}
}

func TestFieldWireShapesStayBackwardCompatible(t *testing.T) {
	sim := fmaNew(t)
	frame := fmaFrame(t, sim, 0.016)
	raw, _ := json.Marshal(frame)
	var fm map[string]any
	_ = json.Unmarshal(raw, &fm)
	for _, k := range []string{"phase", "timeS", "temperatureK", "targetTemperatureK", "fieldOe", "angleDeg",
		"sampleResistivityuOhmCm", "dRhoDT", "criticalTempDerivativeK", "isSuperconducting"} {
		if _, ok := fm[k]; !ok {
			t.Fatalf("FieldFrame lost key %q", k)
		}
	}

	fmaSend(sim, "MEASURE", nil)
	ms := fmaMeasurements(t, sim.DrainEvents())
	raw, _ = json.Marshal(ms[0])
	fm = map[string]any{}
	_ = json.Unmarshal(raw, &fm)
	if _, hasPhase := fm["phase"]; hasPhase {
		t.Fatalf("FieldMeasurement must not carry a phase key")
	}
	if fm["type"] != "MEASUREMENT" || fm["source"] != "manual" {
		t.Fatalf("measurement = %v", fm)
	}
	for _, k := range []string{"seq", "timeS", "temperatureK", "fieldOe", "angleDeg", "resistivityuOhmCm", "isSuperconducting"} {
		if _, ok := fm[k]; !ok {
			t.Fatalf("FieldMeasurement lost key %q", k)
		}
	}
}
