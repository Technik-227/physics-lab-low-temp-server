package simulator

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func newField(t *testing.T) *FieldSimulator {
	t.Helper()
	return NewFieldSimulator().(*FieldSimulator)
}

func send(sim *FieldSimulator, msgType, body string) {
	sim.HandleMessage(msgType, json.RawMessage(body))
}

func errorsOf(evts []any) []FieldError {
	var out []FieldError
	for _, e := range evts {
		if fe, ok := e.(FieldError); ok {
			out = append(out, fe)
		}
	}
	return out
}

func measurementsOf(evts []any) []FieldMeasurement {
	var out []FieldMeasurement
	for _, e := range evts {
		if m, ok := e.(FieldMeasurement); ok {
			out = append(out, m)
		}
	}
	return out
}

// ---- dataset ---------------------------------------------------------------

// The curves are compiled in as Go literals (field_dataset.go); this guards
// them against copy/paste damage (a wrong column count is a compile error, but
// ordering, NaNs and a truncated table are not).
func TestBuiltInDatasetLoads(t *testing.T) {
	if fieldTable == nil || len(fieldTable.curves) != fieldDatasetCurveCount {
		t.Fatalf("fieldTable not loaded correctly: %+v", fieldTable)
	}
	n := len(fieldTable.temps)
	if n != len(fieldRawRows) || n < 2 {
		t.Fatalf("got %d temperature points for %d raw rows", n, len(fieldRawRows))
	}
	for c, ys := range fieldTable.curves {
		if len(ys) != n {
			t.Errorf("curve %d has %d points, want %d", c+1, len(ys), n)
		}
	}
	if s := FieldDatasetSummary(); !strings.Contains(s, "curves") {
		t.Fatalf("unexpected summary %q", s)
	}
}

// Spot checks against ybco_resistivity_curves.csv.
func TestBuiltInDatasetValues(t *testing.T) {
	tb := fieldTable
	last := len(tb.temps) - 1
	if tb.temps[0] != 87.0 || tb.temps[last] != 136.8 {
		t.Fatalf("T range %v..%v, want 87..136.8", tb.temps[0], tb.temps[last])
	}
	if got := tb.curves[0][last]; got != 0.066825 {
		t.Errorf("curve 1 at %v K = %v, want 0.066825", tb.temps[last], got)
	}
	if got := tb.curves[8][2]; got != 0.0003043 {
		t.Errorf("curve 9 at %v K = %v, want 0.0003043", tb.temps[2], got)
	}
	for c := range tb.curves {
		if tb.curves[c][0] != 0 {
			t.Errorf("curve %d must start in the superconducting state (rho=0), got %v", c+1, tb.curves[c][0])
		}
	}
}

func TestNewFieldRhoTableValidation(t *testing.T) {
	type row = [1 + fieldDatasetCurveCount]float64
	at := func(temp float64) row { return row{temp} }
	with := func(r row, col int, v float64) row { r[col] = v; return r }

	if _, err := newFieldRhoTable([]row{at(80), at(81)}); err != nil {
		t.Fatalf("good table rejected: %v", err)
	}
	bad := map[string][]row{
		"empty":         {},
		"one row":       {at(80)},
		"not ascending": {at(81), at(80)},
		"duplicate T":   {at(80), at(80)},
		"NaN T":         {at(80), at(math.NaN())},
		"NaN rho":       {at(80), with(at(81), 3, math.NaN())},
		"Inf rho":       {at(80), with(at(81), 3, math.Inf(1))},
		"negative rho":  {at(80), with(at(81), 9, -1e-3)},
	}
	for name, rows := range bad {
		if _, err := newFieldRhoTable(rows); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestRhoExactAtTabulatedConditions(t *testing.T) {
	tb := fieldTable
	for _, T := range []float64{tb.temps[0], tb.temps[len(tb.temps)/2], 100.25} {
		if got, want := tb.rho(T, 0, 37), tb.interp(0, T); math.Abs(got-want) > 1e-12 {
			t.Errorf("H=0 T=%v: got %v want %v", T, got, want)
		}
		for i, a := range fieldCurveAngles {
			got, want := tb.rho(T, fieldRefOe, a), tb.interp(i+1, T)
			if math.Abs(got-want) > 1e-12 {
				t.Errorf("H=15k alpha=%v T=%v: got %v want %v", a, T, got, want)
			}
		}
	}
}

// ---- command parsing -------------------------------------------------------

func TestFieldNormalizeCmd(t *testing.T) {
	for in, want := range map[string]string{
		"CMD_SET_MAGNETIC_FIELD": "SET_FIELD",
		"cmd_set_magnetic_field": "SET_FIELD",
		"SET_FIELD":              "SET_FIELD",
		" CMD_set_angle ":        "SET_ANGLE",
		"CMD_START_SWEEP":        "START_SWEEP",
		"stop":                   "STOP",
	} {
		if got := fieldNormalizeCmd(in); got != want {
			t.Errorf("normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSetFieldAndAngleClamp(t *testing.T) {
	sim := newField(t)
	send(sim, "CMD_SET_MAGNETIC_FIELD", `{"type":"CMD_SET_MAGNETIC_FIELD","fieldOe":99999}`)
	if sim.fieldOe != fieldMaxOe || sim.phase != fieldPhaseManual {
		t.Fatalf("field=%v phase=%v", sim.fieldOe, sim.phase)
	}
	send(sim, "CMD_SET_MAGNETIC_FIELD", `{"fieldOe":-5}`)
	if sim.fieldOe != 0 {
		t.Fatalf("negative field not clamped: %v", sim.fieldOe)
	}
	send(sim, "CMD_SET_ANGLE", `{"angleDeg":135}`)
	if sim.angleDeg != fieldAngleMaxDeg {
		t.Fatalf("angle not clamped: %v", sim.angleDeg)
	}
	if len(sim.DrainEvents()) != 0 {
		t.Fatal("valid commands must not produce events")
	}
}

func TestNestedPayloadWins(t *testing.T) {
	sim := newField(t)
	send(sim, "SET_FIELD", `{"fieldOe":1000,"payload":{"fieldOe":7000}}`)
	if sim.fieldOe != 7000 {
		t.Fatalf("payload must override top level, got %v", sim.fieldOe)
	}
}

func TestSetTemperatureClampAndMissing(t *testing.T) {
	sim := newField(t)
	send(sim, "CMD_SET_TEMPERATURE", `{"targetTK":10}`)
	if sim.temperatureK != fieldTempMinK {
		t.Fatalf("temperature not clamped: %v", sim.temperatureK)
	}
	send(sim, "CMD_SET_TEMPERATURE", `{}`)
	errs := errorsOf(sim.DrainEvents())
	if len(errs) != 1 || errs[0].Code != FieldErrMissingParam {
		t.Fatalf("want MISSING_PARAM, got %+v", errs)
	}
}

func TestErrorsAreReported(t *testing.T) {
	sim := newField(t)
	send(sim, "CMD_BOGUS", `{"type":"CMD_BOGUS"}`)
	send(sim, "CMD_SET_MAGNETIC_FIELD", `{"fieldOe":"5000"}`) // string, not number
	send(sim, "CMD_SET_ANGLE", `{}`)
	errs := errorsOf(sim.DrainEvents())
	want := []string{FieldErrUnknownCommand, FieldErrInvalidParam, FieldErrMissingParam}
	if len(errs) != len(want) {
		t.Fatalf("got %+v", errs)
	}
	for i, c := range want {
		if errs[i].Code != c || errs[i].Type != "ERROR" {
			t.Errorf("error %d: %+v, want code %s", i, errs[i], c)
		}
	}
	if sim.fieldOe != 0 {
		t.Fatal("a rejected command must not change state")
	}
}

// ---- measurements and sweeps -----------------------------------------------

func TestMeasureSequence(t *testing.T) {
	sim := newField(t)
	send(sim, "CMD_SET_MAGNETIC_FIELD", `{"fieldOe":15000}`)
	send(sim, "CMD_SET_ANGLE", `{"angleDeg":30}`)
	send(sim, "CMD_SET_TEMPERATURE", `{"targetTK":95}`)
	send(sim, "CMD_MEASURE", `{}`)
	send(sim, "CMD_MEASURE", `{}`)
	ms := measurementsOf(sim.DrainEvents())
	if len(ms) != 2 {
		t.Fatalf("want 2 measurements, got %d", len(ms))
	}
	for i, m := range ms {
		if m.Type != "MEASUREMENT" || m.Source != "manual" || m.Seq != i+1 {
			t.Errorf("measurement %d: %+v", i, m)
		}
		if m.TemperatureK != 95 || m.FieldOe != 15000 || m.AngleDeg != 30 {
			t.Errorf("measurement %d has wrong conditions: %+v", i, m)
		}
	}
	if len(sim.DrainEvents()) != 0 {
		t.Fatal("DrainEvents must empty the queue")
	}
}

func TestSweepEmitsOrderedSteps(t *testing.T) {
	sim := newField(t)
	send(sim, "CMD_START_SWEEP", `{"fromK":100,"toK":98,"rateKmin":600,"fieldOe":15000,"angleDeg":0}`)
	var got []FieldMeasurement
	got = append(got, measurementsOf(sim.DrainEvents())...)
	for i := 0; i < 600 && sim.phase == fieldPhaseSweeping; i++ {
		sim.Tick(1.0 / 60)
		got = append(got, measurementsOf(sim.DrainEvents())...)
	}
	if sim.phase != fieldPhaseIdle {
		t.Fatalf("sweep did not finish, phase=%s T=%v", sim.phase, sim.temperatureK)
	}
	wantT := []float64{100, 99.5, 99, 98.5, 98}
	if len(got) != len(wantT) {
		t.Fatalf("want %d measurements, got %d: %+v", len(wantT), len(got), got)
	}
	for i, m := range got {
		if m.Seq != i+1 || m.Source != "sweep" || math.Abs(m.TemperatureK-wantT[i]) > 1e-9 {
			t.Errorf("step %d: %+v, want T=%v seq=%d", i, m, wantT[i], i+1)
		}
		if m.FieldOe != 15000 {
			t.Errorf("step %d field=%v", i, m.FieldOe)
		}
	}
}

func TestConditionsFrozenDuringSweep(t *testing.T) {
	sim := newField(t)
	send(sim, "CMD_START_SWEEP", `{"fromK":120,"toK":100,"rateKmin":1}`)
	sim.DrainEvents()
	send(sim, "CMD_SET_MAGNETIC_FIELD", `{"fieldOe":9000}`)
	send(sim, "CMD_SET_TEMPERATURE", `{"targetTK":90}`)
	errs := errorsOf(sim.DrainEvents())
	if len(errs) != 2 || errs[0].Code != FieldErrBusySweeping || errs[1].Code != FieldErrBusySweeping {
		t.Fatalf("want 2x BUSY_SWEEPING, got %+v", errs)
	}
	if sim.fieldOe != 0 || sim.phase != fieldPhaseSweeping {
		t.Fatalf("sweep state was disturbed: field=%v phase=%v", sim.fieldOe, sim.phase)
	}
	send(sim, "CMD_STOP", `{}`)
	if sim.phase != fieldPhaseIdle {
		t.Fatalf("STOP did not idle the sim: %v", sim.phase)
	}
}

// ---- wire contract ---------------------------------------------------------

func TestWireContract(t *testing.T) {
	sim := newField(t)
	frame, ok := sim.Tick(1.0 / 60)
	if !ok {
		t.Fatal("Tick must always produce a frame")
	}
	var f map[string]any
	b, _ := json.Marshal(frame)
	_ = json.Unmarshal(b, &f)
	for _, k := range []string{"phase", "timeS", "temperatureK", "targetTemperatureK", "fieldOe", "angleDeg",
		"sampleResistivityuOhmCm", "dRhoDT", "criticalTempDerivativeK", "isSuperconducting"} {
		if _, ok := f[k]; !ok {
			t.Errorf("frame lacks key %q", k)
		}
	}
	if _, ok := f["type"]; ok {
		t.Error("frame must not carry a type key")
	}

	send(sim, "CMD_MEASURE", `{}`)
	send(sim, "CMD_NOPE", `{}`)
	for _, e := range sim.DrainEvents() {
		var m map[string]any
		b, _ := json.Marshal(e)
		_ = json.Unmarshal(b, &m)
		if _, has := m["phase"]; has {
			t.Errorf("event %v must not have a phase key", m)
		}
		if m["type"] != "MEASUREMENT" && m["type"] != "ERROR" {
			t.Errorf("unexpected event type %v", m["type"])
		}
	}
}
