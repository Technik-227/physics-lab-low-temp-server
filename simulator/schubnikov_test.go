package simulator

import (
	"encoding/json"
	"math"
	"testing"
)

func TestSchNormalizeField(t *testing.T) {
	cases := []struct {
		in, want float64
		ok       bool
	}{
		{7, 7, true},
		{15, 15, true},
		{10.4, 10, true},
		{10.6, 11, true},
		{0, 7, true},
		{-3, 7, true},
		{99, 15, true},
		{math.NaN(), 0, false},
		{math.Inf(1), 0, false},
	}
	for _, c := range cases {
		got, ok := schNormalizeField(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("schNormalizeField(%v) = %v, %v; want %v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestSchMeasureChain(t *testing.T) {
	for curve := 1; curve <= schCurveCount; curve++ {
		for h := schFieldMinOe; h <= schFieldMaxOe; h += schFieldStepOe {
			m := schMeasure(curve, 300, h, true, 0, 0)
			if m.CurrentI != schSampleCurrentMA || m.FieldH != h {
				t.Fatalf("curve %d H %v: bad I/H %+v", curve, h, m)
			}
			if want := m.VoltageU / m.CurrentI; math.Abs(m.ResistanceR-want) > 1e-12*math.Max(1, want) {
				t.Errorf("curve %d H %v: R = %v, want U/I = %v", curve, h, m.ResistanceR, want)
			}
			want := schRhoModel(curve, 300, h)
			if math.Abs(m.ResistivityRho-want) > 1e-9*math.Max(1, want) {
				t.Errorf("curve %d H %v: rho = %v, want %v", curve, h, m.ResistivityRho, want)
			}
			if m.ResistivityRho > 800 {
				t.Errorf("curve %d H %v: rho %v exceeds the fixed 0–800 chart range", curve, h, m.ResistivityRho)
			}
		}
	}
}

func TestSchMeasureIdle(t *testing.T) {
	m := schMeasure(1, 100, 9, false, 1, 1)
	want := SchubnikovMeasurement{FieldH: 9}
	if m != want {
		t.Errorf("idle measurement = %+v, want %+v", m, want)
	}
}

func TestSchFrameJSONKeys(t *testing.T) {
	raw, err := json.Marshal(SchubnikovFrame{})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"currentI", "fieldH", "voltageU", "resistanceR", "resistivityRho", "phase", "curve", "temperatureK", "ack"} {
		if _, ok := m[k]; !ok {
			t.Errorf("frame JSON is missing key %q", k)
		}
	}
}

func TestSchCommandsKeepFieldInRange(t *testing.T) {
	s := NewSchubnikovSession()
	s.Apply(SchubnikovCommand{Type: schCmdSetField, Payload: json.RawMessage(`{"fieldH":99}`)})
	if f := s.Snapshot(); f.FieldH != schFieldMaxOe {
		t.Errorf("after SET_FIELD 99: H = %v, want %v", f.FieldH, schFieldMaxOe)
	}
	s.Apply(SchubnikovCommand{Type: schCmdSetField, Payload: json.RawMessage(`{}`)})
	if f := s.Snapshot(); f.FieldH != schFieldMaxOe {
		t.Errorf("SET_FIELD without a value must be ignored, H = %v", f.FieldH)
	}
	s.Apply(SchubnikovCommand{Type: schCmdStartSweep, Payload: json.RawMessage(`{"curve":8,"mode":"continuous","fieldH":3}`)})
	f := s.Snapshot()
	if f.Curve != 8 || f.FieldH != schFieldMinOe || f.Phase != schPhaseLowering {
		t.Errorf("after START_SWEEP: %+v", f)
	}
}
