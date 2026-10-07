package simulator

import (
	"encoding/csv"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
)

func datasetPath() string {
	if p := os.Getenv("THERMAL_CSV"); p != "" {
		return p
	}
	return "testdata/superconductivity_resistivity_dataset_1k_to_300k.csv"
}

func parseYBuffer(t *testing.T, data string) []float64 {
	t.Helper()
	if !strings.HasPrefix(data, "y:") {
		t.Fatalf("y payload must start with \"y:\", got %q", data[:min(8, len(data))])
	}
	toks := strings.Split(strings.TrimPrefix(data, "y:"), "#")
	if len(toks) != curvePointCount {
		t.Fatalf("expected %d values, got %d", curvePointCount, len(toks))
	}
	out := make([]float64, len(toks))
	for i, tok := range toks {
		v, err := strconv.ParseFloat(tok, 64)
		if err != nil {
			t.Fatalf("value %d: %v", i, err)
		}
		out[i] = v
	}
	return out
}

func TestCurveBufferMatchesDataset(t *testing.T) {
	f, err := os.Open(datasetPath())
	if err != nil {
		t.Skipf("dataset not available (%v); set THERMAL_CSV", err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	ref := map[float64][]float64{}
	for _, r := range rows[1:] {
		tk, _ := strconv.ParseFloat(r[0], 64)
		vals := make([]float64, len(r)-1)
		for i := range vals {
			vals[i], _ = strconv.ParseFloat(r[i+1], 64)
		}
		ref[tk] = vals
	}

	const tol = 1e-4
	worst := 0.0
	checked := 0
	for idx := range sampleConfigs {
		sim := NewThermalSimulator().(*ThermalSimulator)
		sim.sampleIndex = idx
		data, _, _ := sim.buildCurve(curveGrid())
		ys := parseYBuffer(t, data)
		for i, tk := range curveGrid() {
			want, ok := ref[tk]
			if !ok {
				continue
			}
			got := ys[i] * 1e3 // Ohm*cm -> mOhm*cm
			d := math.Abs(got - want[idx])
			if d > worst {
				worst = d
			}
			if d > tol {
				t.Errorf("curve %d, T=%g K: got %.6f, dataset %.4f (|diff| %.2e)", idx+1, tk, got, want[idx], d)
			}
			checked++
		}
	}
	t.Logf("compared %d points, worst |diff| = %.2e mOhm*cm", checked, worst)
}

func TestTransitionSwitchLimits(t *testing.T) {
	if transitionSwitch(10, 0, 2) != 1 {
		t.Fatal("S must be 1 for Tc = 0")
	}
	if got := transitionSwitch(50, 50, 2); math.Abs(got-0.5) > 1e-15 {
		t.Fatalf("S(Tc) = %v, want 0.5", got)
	}
	for _, x := range []float64{-1e6, -709, 0, 709, 1e6} {
		v := transitionSwitch(x, 0.5, 0.1)
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
			t.Fatalf("S out of range / non-finite at T=%g: %v", x, v)
		}
	}
}

func TestNoOverloadAndFinite(t *testing.T) {
	for idx := range sampleConfigs {
		sim := NewThermalSimulator().(*ThermalSimulator)
		sim.sampleIndex = idx
		for _, h := range []float64{0, 100, 306, 650} {
			sim.solenoidCurrentA = h / solenoidOePerAmp
			for _, tk := range curveGrid() {
				e := sim.evalAt(tk)
				if math.IsNaN(e.rhoOhmCm) || math.IsInf(e.rhoOhmCm, 0) || e.rhoOhmCm < 0 {
					t.Fatalf("curve %d H=%g T=%g: rho = %v", idx+1, h, tk, e.rhoOhmCm)
				}
				if e.overload {
					t.Fatalf("curve %d H=%g T=%g: unexpected meter overload (rho=%v)", idx+1, h, tk, e.rhoOhmCm)
				}
			}
		}
	}
}
