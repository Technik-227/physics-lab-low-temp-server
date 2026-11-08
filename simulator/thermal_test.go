package simulator

import (
	"encoding/csv"
	"encoding/json"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
)

func loadCSV(t *testing.T) (T, Kn, Ks []float64) {
	t.Helper()
	b, err := os.ReadFile("testdata/teploprovodnost_svintsa_K_T.csv")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\ufeff"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows[1:] {
		f := func(s string) float64 {
			v, e := strconv.ParseFloat(s, 64)
			if e != nil {
				t.Fatal(e)
			}
			return v
		}
		T, Kn, Ks = append(T, f(r[0])), append(Kn, f(r[1])), append(Ks, f(r[2]))
	}
	return
}

func TestDatasetMatchesCSV(t *testing.T) {
	T, Kn, Ks := loadCSV(t)
	if len(T) != pbDatasetPoints {
		t.Fatalf("rows %d != %d", len(T), pbDatasetPoints)
	}
	for i := range T {
		if pbDatasetT[i] != T[i] || pbLambdaNTable[i] != Kn[i] || pbLambdaSCTable[i] != Ks[i] {
			t.Fatalf("row %d differs from CSV", i)
		}
		if pbLambdaN(T[i]) != Kn[i] || pbLambdaSC(T[i]) != Ks[i] {
			t.Fatalf("interp at knot %.3f K not exact: Kn %v Ks %v", T[i], pbLambdaN(T[i]), pbLambdaSC(T[i]))
		}
	}
	// start, peak and merge point
	if pbLambdaN(0) != 0 || pbLambdaSC(0) != 0 {
		t.Fatal("curves must start at (0 K, 0)")
	}
	if pbLambdaN(1.01) != 80.61 || pbLambdaSC(1.01) != 2.05 {
		t.Fatal("1.01 K values wrong")
	}
	if pbLambdaN(2.222) != 126.04 {
		t.Fatal("Kn peak wrong")
	}
	// transition constant matches the data: first knot where Ks == Kn (beyond the origin)
	for i := 1; i < len(T); i++ {
		if Ks[i] == Kn[i] {
			if T[i] != pbTransitionK {
				t.Fatalf("pbTransitionK %v != first merge knot %v", pbTransitionK, T[i])
			}
			for j := i; j < len(T); j++ {
				if Ks[j] != Kn[j] {
					t.Fatalf("columns diverge again at %v", T[j])
				}
			}
			break
		}
	}
	for i := range T {
		if T[i] < pbTransitionK && !(Ks[i] <= Kn[i]) {
			t.Fatalf("Ks > Kn below transition at %v", T[i])
		}
	}
}

func TestPchipMatchesScipy(t *testing.T) {
	var ref struct{ T, N, S []float64 }
	b, _ := os.ReadFile("testdata/scipy_ref.json")
	var raw struct {
		T []float64 `json:"t"`
		N []float64 `json:"n"`
		S []float64 `json:"s"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	ref.T, ref.N, ref.S = raw.T, raw.N, raw.S
	worst := 0.0
	for i, x := range ref.T {
		worst = math.Max(worst, math.Max(math.Abs(pbLambdaN(x)-ref.N[i]), math.Abs(pbLambdaSC(x)-ref.S[i])))
	}
	t.Logf("max |go - scipy PCHIP| = %.3g over %d points", worst, len(ref.T))
	if worst > 1e-9 {
		t.Fatalf("PCHIP deviates from scipy by %g", worst)
	}
}

func TestNoOvershoot(t *testing.T) {
	for name, tab := range map[string]*[pbDatasetPoints]float64{"Kn": &pbLambdaNTable, "Ks": &pbLambdaSCTable} {
		f := pbLambdaN
		if name == "Ks" {
			f = pbLambdaSC
		}
		for i := 0; i < pbDatasetPoints-1; i++ {
			lo, hi := math.Min(tab[i], tab[i+1]), math.Max(tab[i], tab[i+1])
			for k := 0; k <= 50; k++ {
				x := pbDatasetT[i] + (pbDatasetT[i+1]-pbDatasetT[i])*float64(k)/50
				if v := f(x); v < lo-1e-9 || v > hi+1e-9 {
					t.Fatalf("%s overshoot at %.4f K: %v not in [%v,%v]", name, x, v, lo, hi)
				}
			}
		}
	}
}

func TestStateAndFieldMapping(t *testing.T) {
	if pbCurveForField(300) != 1 || pbCurveForField(0) != 2 || pbFieldForCurve(1) != 300 || pbFieldForCurve(2) != 0 {
		t.Fatal("curve <-> field mapping")
	}
	for _, T := range pbDatasetT {
		if pbIsSuperconducting(T, 300) {
			t.Fatalf("300 Oe must be normal at %.3f K", T)
		}
		want := T < pbTransitionK
		if pbIsSuperconducting(T, 0) != want {
			t.Fatalf("0 Oe state wrong at %.3f K", T)
		}
	}
}

type runResult struct {
	pts    []pbPoint
	phases map[string]bool
}

func runSweep(t *testing.T, field float64, mode string) []pbPoint {
	t.Helper()
	sim := NewThermalSimulator().(*ThermalSimulator)
	var pts []pbPoint
	collect := func(v any, ok bool) {
		if !ok {
			return
		}
		pts = append(pts, v.(pbEnvelope).Payload.(pbFrame).Points...)
	}
	send := func(cmd string, payload string) {
		sim.HandleMessage(cmd, json.RawMessage(`{"type":"`+cmd+`","payload":`+payload+`,"seq":1}`))
		collect(sim.FlushCommands())
	}
	send("CMD_START_SWEEP", `{"fieldH":`+strconv.FormatFloat(field, 'f', -1, 64)+`,"mode":"`+mode+`"}`)
	for n := 0; n < 100000 && sim.phase != pbPhaseCompleted; n++ {
		if sim.phase == pbPhaseMeasuring && mode == pbModeDiscrete {
			send("CMD_STEP", `{}`)
			continue
		}
		collect(sim.Tick(1.0 / 60))
	}
	if sim.phase != pbPhaseCompleted {
		t.Fatal("sweep did not complete")
	}
	return pts
}

func TestSweepEmissionMatchesCSV(t *testing.T) {
	T, Kn, Ks := loadCSV(t)
	for _, mode := range []string{pbModeContinuous, pbModeDiscrete} {
		for _, tc := range []struct {
			field float64
			curve int
			col   []float64
			sc    func(T float64) bool
		}{
			{300, 1, Kn, func(float64) bool { return false }},
			{0, 2, Ks, func(T float64) bool { return T < pbTransitionK }},
		} {
			pts := runSweep(t, tc.field, mode)
			if len(pts) != 100 {
				t.Fatalf("%s H=%v: %d points", mode, tc.field, len(pts))
			}
			for i, p := range pts {
				if p.Index != i || p.Curve != tc.curve || p.TemperatureK != T[i] || p.LambdaWmK != tc.col[i] || p.FieldH != tc.field {
					t.Fatalf("%s H=%v point %d: %+v", mode, tc.field, i, p)
				}
				if p.IsSuperconducting != tc.sc(T[i]) {
					t.Fatalf("%s H=%v point %d SC flag %v", mode, tc.field, i, p.IsSuperconducting)
				}
				if p.LambdaWmK > 0 { // lambda = P*l/(dT*S) must reproduce the dataset value
					lam := (p.PowerMW * 1e-3 * tapGapM) / (p.DeltaTK * sampleAreaM2)
					if math.Abs(lam-p.LambdaWmK) > 1e-9*p.LambdaWmK {
						t.Fatalf("point %d: lambda from P,dT = %v, dataset %v", i, lam, p.LambdaWmK)
					}
				} else if p.PowerMW != 0 || p.DeltaTK != 0 {
					t.Fatalf("origin point must be fully zero: %+v", p)
				}
			}
			if pts[0].TemperatureK != 0 || pts[0].LambdaWmK != 0 {
				t.Fatal("first point is not (0 K, 0)")
			}
			t.Logf("%-10s H=%3.0f Oe -> curve %d: 100 points == CSV column, T=%.3f..%.3f K", mode, tc.field, tc.curve, pts[0].TemperatureK, pts[99].TemperatureK)
		}
	}
}

func TestGetCurve(t *testing.T) {
	T, Kn, Ks := loadCSV(t)
	sim := NewThermalSimulator().(*ThermalSimulator)
	sim.HandleMessage("CMD_GET_CURVE", json.RawMessage(`{"type":"CMD_GET_CURVE","payload":{}}`))
	evs := sim.DrainEvents()
	if len(evs) != 1 {
		t.Fatalf("%d events", len(evs))
	}
	m := evs[0].(pbEnvelope).Payload.(map[string]any)
	xs, n, s := m["temperatureK"].([]float64), m["lambdaN"].([]float64), m["lambdaSC"].([]float64)
	for i := range T {
		if xs[i] != T[i] || n[i] != Kn[i] || s[i] != Ks[i] {
			t.Fatalf("CURVE_DATA row %d mismatch", i)
		}
	}
}
