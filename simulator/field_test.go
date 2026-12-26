package simulator

import (
	"encoding/csv"
	"encoding/json"
	"math"
	"os"
	"strconv"
	"testing"
)

func newTestFieldSim(t *testing.T) *FieldSimulator {
	t.Helper()
	sim, ok := NewFieldSimulator().(*FieldSimulator)
	if !ok {
		t.Fatal("NewFieldSimulator is not a *FieldSimulator")
	}
	return sim
}

func send(sim *FieldSimulator, typ string, payload map[string]any) {
	payload["type"] = typ
	raw, _ := json.Marshal(payload)
	sim.HandleMessage(typ, raw)
}

// measurements drains the event queue and returns the MEASUREMENT events.
func measurements(sim *FieldSimulator) []FieldMeasurement {
	var out []FieldMeasurement
	for _, e := range sim.DrainEvents() {
		if m, ok := e.(FieldMeasurement); ok {
			out = append(out, m)
		}
	}
	return out
}

// runSweep performs a complete default sweep (136.8 -> 87.0 K) and returns the readings.
func runSweep(sim *FieldSimulator, extra map[string]any) []FieldMeasurement {
	p := map[string]any{"fromK": 136.8, "toK": 87.0, "rateKmin": 600.0}
	for k, v := range extra {
		p[k] = v
	}
	send(sim, "CMD_START_SWEEP", p)
	var out []FieldMeasurement
	out = append(out, measurements(sim)...)
	for i := 0; i < 20000 && sim.phase == fieldPhaseSweeping; i++ {
		sim.Tick(1.0 / 60)
		out = append(out, measurements(sim)...)
	}
	return out
}

// The built-in rows must be identical to ybco_resistivity_curves.csv (the test
// is skipped when the CSV is not next to the sources; the server never reads it).
func TestDatasetMatchesCSV(t *testing.T) {
	f, err := os.Open("ybco_resistivity_curves.csv")
	if err != nil {
		t.Skip("ybco_resistivity_curves.csv not present")
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	recs = recs[1:]
	if len(recs) != len(fieldRawRows) || len(fieldRawRows) != 100 {
		t.Fatalf("rows: csv %d, built-in %d", len(recs), len(fieldRawRows))
	}
	for i, rec := range recs {
		if len(rec) != 1+fieldDatasetCurveCount {
			t.Fatalf("row %d has %d columns", i+1, len(rec))
		}
		for c, cell := range rec {
			want, _ := strconv.ParseFloat(cell, 64)
			if fieldRawRows[i][c] != want {
				t.Fatalf("row %d col %d: built-in %v, csv %v", i+1, c, fieldRawRows[i][c], want)
			}
		}
	}
	if last := fieldRawRows[99]; last[0] != 136.8 || last[1] != 0.066825 {
		t.Fatalf("last row = %v", last)
	}
}

func TestAngleAtZeroFieldAppliesDatasetField(t *testing.T) {
	sim := newTestFieldSim(t)
	if sim.fieldOe != 0 || sim.angleDeg != 0 {
		t.Fatalf("initial state H=%v a=%v", sim.fieldOe, sim.angleDeg)
	}
	send(sim, "CMD_SET_ANGLE", map[string]any{"angleDeg": 20.0})
	if sim.fieldOe != fieldRefOe || sim.angleDeg != 20 {
		t.Fatalf("after SET_ANGLE 20: H=%v a=%v", sim.fieldOe, sim.angleDeg)
	}
	// the 0 deg preset also selects an angle curve at zero field
	send(sim, "CMD_SET_FIELD", map[string]any{"fieldOe": 0.0})
	if sim.fieldOe != 0 || sim.angleDeg != 0 {
		t.Fatalf("zero field must reset alpha: H=%v a=%v", sim.fieldOe, sim.angleDeg)
	}
	send(sim, "CMD_SET_ANGLE", map[string]any{"angleDeg": 0.0})
	if sim.fieldOe != fieldRefOe || sim.angleDeg != 0 {
		t.Fatalf("SET_ANGLE 0 at H=0: H=%v a=%v", sim.fieldOe, sim.angleDeg)
	}
	// contradictory request: alpha wins
	send(sim, "CMD_SET_FIELD", map[string]any{"fieldOe": 0.0, "angleDeg": 45.0})
	if sim.fieldOe != fieldRefOe || sim.angleDeg != 45 {
		t.Fatalf("H=0 + a=45: H=%v a=%v", sim.fieldOe, sim.angleDeg)
	}
	// restoring H = 0, alpha = 0 after a reconnect stays zero field
	send(sim, "CMD_SET_FIELD", map[string]any{"fieldOe": 0.0, "angleDeg": 0.0})
	if sim.fieldOe != 0 || sim.angleDeg != 0 {
		t.Fatalf("restore H=0 a=0: H=%v a=%v", sim.fieldOe, sim.angleDeg)
	}
}

func TestSweepsUseTheColumnOfTheSelectedAngle(t *testing.T) {
	cols := map[float64]int{0: 2, 5: 3, 10: 4, 20: 5, 30: 6, 45: 7, 60: 8, 90: 9}
	sim := newTestFieldSim(t)

	// Curve 1 first: default conditions H = 0, alpha = 0.
	got := runSweep(sim, nil)
	if len(got) != 100 {
		t.Fatalf("H=0 sweep registered %d points, want 100", len(got))
	}
	for _, m := range got {
		if m.FieldOe != 0 || m.AngleDeg != 0 {
			t.Fatalf("H=0 sweep reading has H=%v a=%v", m.FieldOe, m.AngleDeg)
		}
	}

	rhoAt := map[float64]float64{} // alpha -> rho at 91.5273 K
	for _, a := range []float64{0, 20, 45, 90} {
		send(sim, "CMD_SET_ANGLE", map[string]any{"angleDeg": a})
		got := runSweep(sim, map[string]any{"fieldOe": sim.fieldOe, "angleDeg": a})
		if len(got) != 100 {
			t.Fatalf("alpha=%v: %d points, want 100", a, len(got))
		}
		for _, m := range got {
			if m.FieldOe != fieldRefOe || m.AngleDeg != a {
				t.Fatalf("alpha=%v: reading has H=%v a=%v", a, m.FieldOe, m.AngleDeg)
			}
			var row [1 + fieldDatasetCurveCount]float64
			found := false
			for _, r := range fieldRawRows {
				if r[0] == m.TemperatureK {
					row, found = r, true
					break
				}
			}
			if !found {
				t.Fatalf("alpha=%v: T=%v is not on the dataset grid", a, m.TemperatureK)
			}
			if m.ResistivityuOhmCm != row[cols[a]] {
				t.Fatalf("alpha=%v T=%v: rho=%v, dataset column %d = %v", a, m.TemperatureK, m.ResistivityuOhmCm, cols[a], row[cols[a]])
			}
			if m.TemperatureK == 91.5273 {
				rhoAt[a] = m.ResistivityuOhmCm
			}
		}
	}
	// the transition foot broadens as alpha grows -> four different values
	seen := map[float64]bool{}
	for a, v := range rhoAt {
		if seen[v] {
			t.Fatalf("alpha=%v gives the same rho(91.5 K) as another angle: %v", a, v)
		}
		seen[v] = true
	}
	if !(rhoAt[0] < rhoAt[20] && rhoAt[20] < rhoAt[45] && rhoAt[45] < rhoAt[90]) {
		t.Fatalf("rho(91.5 K) must grow with alpha: %v", rhoAt)
	}
}

func TestUpperSaddle(t *testing.T) {
	want := []struct {
		field, angle, temp float64
	}{
		{0, 0, 93.0364},
		{fieldRefOe, 0, 93.0364},
		{fieldRefOe, 5, 93.0364},
		{fieldRefOe, 10, 93.5394},
		{fieldRefOe, 20, 93.5394},
		{fieldRefOe, 30, 94.0424},
		{fieldRefOe, 45, 94.0424},
		{fieldRefOe, 60, 94.0424},
		{fieldRefOe, 90, 94.5455},
	}
	for _, w := range want {
		s, ok := fieldTable.upperSaddle(w.field, w.angle)
		if !ok || math.Abs(s.TempK-w.temp) > 1e-9 {
			t.Errorf("H=%v a=%v: saddle %v (ok=%v), want %v K", w.field, w.angle, s.TempK, ok, w.temp)
		}
	}
	sim := newTestFieldSim(t)
	send(sim, "CMD_SET_ANGLE", map[string]any{"angleDeg": 45.0})
	fr, _ := sim.Tick(1.0 / 60)
	frame := fr.(FieldFrame)
	if !frame.HasUpperSaddle || frame.UpperSaddleTempK != 94.0424 {
		t.Fatalf("frame saddle = %v / %v", frame.HasUpperSaddle, frame.UpperSaddleTempK)
	}
}

func TestMaxRhoAtTopOfRange(t *testing.T) {
	r := fieldTable.rho(136.8, 15000, 30)
	if r != 0.066825 {
		t.Fatalf("rho(136.8 K) = %v", r)
	}
}
