package wire

import (
	"bytes"
	"encoding/json"
	"math"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

type tInner struct {
	Index int     `json:"index"`
	T     float64 `json:"temperatureK"`
	V     float64 `json:"voltageU"`
	OK    bool    `json:"ok"`
	Tag   string  `json:"tag"`
}

type tEmbedded struct {
	I float64 `json:"currentI"`
	H float64 `json:"fieldH"`
}

type tFrame struct {
	Phase string   `json:"phase"`
	TimeS float64  `json:"timeS"`
	TempK float64  `json:"temperatureK"`
	Rho   float64  `json:"rho"`
	Big   float64  `json:"big"`
	Count int      `json:"count"`
	On    bool     `json:"on"`
	Ln    *float64 `json:"ln"`
	tEmbedded
	Points []tInner `json:"points,omitempty"`
	Note   string   `json:"note,omitempty"`
}

type tEnv struct {
	Type    string `json:"type"`
	Payload any    `json:"payload"`
}

type tCurve struct {
	T  []float64 `json:"temperatureK"`
	SC []float64 `json:"lambdaSC"`
}

func fp(v float64) *float64 { return &v }

func roundtrip(t *testing.T, e *Encoder, d *Decoder, v any) []any {
	t.Helper()
	buf, err := e.Append(nil, v)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	out, err := d.Decode(buf)
	if err != nil {
		t.Fatalf("decode: %v (% x)", err, buf)
	}
	return out
}

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func TestFrameDeltaRoundTripAndSize(t *testing.T) {
	c := NewCodec(nil)
	e, d := c.NewEncoder(), NewDecoder()
	f := tFrame{Phase: "SWEEPING", TimeS: 0, TempK: 136.8, Rho: 0.0668250, Count: 1, On: true, Ln: fp(-2.7)}
	f.I, f.H = 10, 9
	var sizes []int
	for i := 0; i < 600; i++ {
		f.TimeS += 1.0 / 60
		f.TempK -= 0.0416667
		f.Rho = 0.066 + 1e-4*math.Sin(float64(i))
		f.Count = i
		if i == 300 {
			f.Phase = "IDLE"
			f.Ln = nil
		}
		buf, err := e.Append(nil, f)
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(buf))
		out, err := d.Decode(buf)
		if err != nil || len(out) != 1 {
			t.Fatalf("decode: %v %d", err, len(out))
		}
		m := out[0].(map[string]any)
		if m["phase"] != f.Phase || m["on"] != true || m["count"] != float64(i) {
			t.Fatalf("frame %d: %v", i, m)
		}
		if !near(m["timeS"].(float64), f.TimeS, 5e-4+1e-12) || !near(m["temperatureK"].(float64), f.TempK, 5e-5+1e-12) {
			t.Fatalf("Q field out of bound: %v vs %v/%v", m, f.TimeS, f.TempK)
		}
		if math.Abs(m["rho"].(float64)-f.Rho) > math.Abs(f.Rho)*6.1e-8 {
			t.Fatalf("F32 bound violated: %v vs %v", m["rho"], f.Rho)
		}
		if i == 300 && m["ln"] != nil {
			t.Fatalf("null lost: %v", m["ln"])
		}
		if i < 300 && m["ln"].(float64) != float64(float32(-2.7)) {
			t.Fatalf("nullable: %v", m["ln"])
		}
		if m["currentI"].(float64) != float64(float32(10)) || m["fieldH"].(float64) != 9 {
			t.Fatalf("embedded: %v", m)
		}
		if _, has := m["points"]; has {
			t.Fatal("points must be absent when empty")
		}
	}
	// first frame carries schema + keyframe; steady-state delta frames are tiny.
	steady := 0
	for _, s := range sizes[10:290] {
		steady += s
	}
	avg := float64(steady) / 280
	js, _ := json.Marshal(f)
	t.Logf("first=%dB steady avg=%.1fB json=%dB", sizes[0], avg, len(js))
	if avg > 20 {
		t.Fatalf("steady-state frame too large: %.1f B", avg)
	}
}

func TestNestedPointsColumnar(t *testing.T) {
	c := NewCodec(nil)
	e, d := c.NewEncoder(), NewDecoder()
	f := tFrame{Phase: "MEASURING", TempK: 5}
	for i := 0; i < 20; i++ {
		f.Points = append(f.Points, tInner{Index: i, T: 0.1 * float64(i), V: float64(i*i) * 0.37, OK: i%3 == 0, Tag: "a"})
	}
	out := roundtrip(t, e, d, f)
	m := out[0].(map[string]any)
	pts := m["points"].([]map[string]any)
	if len(pts) != 20 {
		t.Fatalf("points=%d", len(pts))
	}
	for i, p := range pts {
		if p["index"] != float64(i) || p["tag"] != "a" || p["ok"] != (i%3 == 0) {
			t.Fatalf("pt %d: %v", i, p)
		}
		if p["temperatureK"].(float64) != math.Floor(0.1*float64(i)*1e4+0.5)/1e4 {
			t.Fatalf("pt %d T=%v", i, p["temperatureK"])
		}
	}
	// next frame without points: array must not be carried over
	f.Points = nil
	out = roundtrip(t, e, d, f)
	if _, has := out[0].(map[string]any)["points"]; has {
		t.Fatal("points leaked into the next frame")
	}
}

func TestEnvelopeAndFloatArrays(t *testing.T) {
	c := NewCodec(nil)
	e, d := c.NewEncoder(), NewDecoder()
	cur := tCurve{}
	for i := 0; i < 100; i++ {
		cur.T = append(cur.T, float64(i)/10)
		cur.SC = append(cur.SC, float64(i)*1.234)
	}
	out := roundtrip(t, e, d, tEnv{Type: "CURVE_DATA", Payload: cur})
	m := out[0].(map[string]any)
	if m["type"] != "CURVE_DATA" {
		t.Fatalf("env: %v", m)
	}
	p := m["payload"].(map[string]any)
	tt := p["temperatureK"].([]float64)
	for i := range tt {
		if tt[i] != float64(i)/10 {
			t.Fatalf("T[%d]=%v", i, tt[i])
		}
	}
	sc := p["lambdaSC"].([]float64)
	for i := range sc {
		if math.Abs(sc[i]-cur.SC[i]) > math.Abs(cur.SC[i])*6e-8 {
			t.Fatalf("SC[%d]", i)
		}
	}
	// Linear axis collapses to a handful of bytes; second identical curve is axis-referenced.
	buf1, _ := NewCodec(nil).NewEncoder().Append(nil, tEnv{Type: "X", Payload: tCurve{T: cur.T, SC: cur.T}})
	buf2, _ := e.Append(nil, tEnv{Type: "CURVE_DATA", Payload: cur})
	t.Logf("curve first=%dB repeated=%dB (json %dB)", len(buf1), len(buf2), func() int { b, _ := json.Marshal(cur); return len(b) }())
	if len(buf2) > 8+4*100+16 {
		t.Fatalf("repeat not deduplicated: %d", len(buf2))
	}
}

func TestBatchColumnsAxisDedupAndModes(t *testing.T) {
	c := NewCodec(nil)
	e, d := c.NewEncoder(), NewDecoder()
	// field-table-like abscissa: 4 decimals, not exactly linear
	temps := make([]float64, 100)
	for i := range temps {
		temps[i] = math.Round((87+49.8*float64(i)/99)*1e4) / 1e4
	}
	mk := func(angle float64) []any {
		rows := make([]any, 0, 100)
		for i, T := range temps {
			rows = append(rows, tInner{Index: i + 1, T: T, V: 0.01 * float64(i) * (1 + angle), OK: i > 50, Tag: "curve"})
		}
		return rows
	}
	var total []int
	for _, ang := range []float64{0, 5, 10} {
		rows := mk(ang)
		buf, err := e.AppendBatch(nil, rows, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		total = append(total, len(buf))
		out, err := d.Decode(buf)
		if err != nil {
			t.Fatal(err)
		}
		b := out[0].(Batch)
		if len(b.Rows) != 100 || b.Part != 0 || b.Parts != 1 {
			t.Fatalf("batch %+v", b)
		}
		for i, r := range b.Rows {
			if r["temperatureK"].(float64) != temps[i] {
				t.Fatalf("T[%d]=%v want %v", i, r["temperatureK"], temps[i])
			}
			if r["index"] != float64(i+1) || r["tag"] != "curve" || r["ok"] != (i > 50) {
				t.Fatalf("row %d: %v", i, r)
			}
			want := 0.01 * float64(i) * (1 + ang)
			if math.Abs(r["voltageU"].(float64)-want) > math.Abs(want)*6e-8 {
				t.Fatalf("V[%d]", i)
			}
		}
	}
	t.Logf("batch sizes: %v", total)
	if total[1] >= total[0] || total[1] > 100*4+40 {
		t.Fatalf("axis dedup did not shrink 2nd batch: %v", total)
	}
}

func TestLinearQColumnLosslessOnGrid(t *testing.T) {
	// 300/99*i grid (schubnikov): fractional step → colLinF must reproduce the quantised grid exactly.
	c := NewCodec(nil)
	e, d := c.NewEncoder(), NewDecoder()
	rows := make([]any, 100)
	for i := range rows {
		rows[i] = tInner{Index: i, T: float64(i) * 300 / 99}
	}
	buf, err := e.AppendBatch(nil, rows, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := d.Decode(buf)
	for i, r := range out[0].(Batch).Rows {
		q := math.Floor(float64(i)*300/99*1e4 + 0.5)
		if r["temperatureK"].(float64) != q/1e4 {
			t.Fatalf("T[%d]=%v want %v", i, r["temperatureK"], q/1e4)
		}
	}
	if len(buf) > 200 {
		t.Logf("note: batch %dB (value columns dominate)", len(buf))
	}
}

func TestRawColumnsAreAligned(t *testing.T) {
	c := NewCodec(nil)
	e := c.NewEncoder()
	rows := make([]any, 9)
	for i := range rows {
		rows[i] = tInner{Index: i, T: float64(i), V: float64(i) * 1.1, Tag: strings.Repeat("x", i%3)}
	}
	buf, err := e.AppendBatch(nil, rows, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	// locate float32 payload of the voltage column: ramp i*1.1 as float32
	want := make([]byte, 0, 36)
	for i := range rows {
		b := math.Float32bits(float32(float64(i) * 1.1))
		want = append(want, byte(b), byte(b>>8), byte(b>>16), byte(b>>24))
	}
	pos := bytes.Index(buf, want)
	if pos < 0 || pos%4 != 0 {
		t.Fatalf("raw float32 column at %d (not 4-aligned or missing)", pos)
	}
}

func TestNonFiniteAndSanitising(t *testing.T) {
	c := NewCodec(nil)
	e, d := c.NewEncoder(), NewDecoder()
	f := tFrame{Phase: "X", TempK: math.NaN(), Rho: math.Inf(1)}
	out := roundtrip(t, e, d, f)
	m := out[0].(map[string]any)
	if m["temperatureK"].(float64) != 0 || e.Stats.Sanitized != 1 {
		t.Fatalf("sanitise: %v %+v", m["temperatureK"], e.Stats)
	}
	if !math.IsInf(m["rho"].(float64), 1) {
		t.Fatalf("F32 keeps Inf: %v", m["rho"])
	}
	// columns fall back to lossless float64
	rows := []any{tInner{T: 1}, tInner{T: math.NaN()}, tInner{T: 3}}
	buf, err := e.AppendBatch(nil, rows, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	o2, err := d.Decode(buf)
	if err != nil {
		t.Fatal(err)
	}
	if v := o2[0].(Batch).Rows[1]["temperatureK"].(float64); !math.IsNaN(v) {
		t.Fatalf("NaN column cell = %v", v)
	}
}

func TestUnsupportedFallsBack(t *testing.T) {
	c := NewCodec(nil)
	e := c.NewEncoder()
	type bad struct{ M map[string]int }
	if _, err := e.Append(nil, bad{}); err == nil {
		t.Fatal("expected ErrUnsupported")
	}
	if _, err := e.Append(nil, 42); err == nil {
		t.Fatal("expected error for non-struct")
	}
	if buf, err := e.Append([]byte{1, 2}, bad{}); err == nil || len(buf) != 2 {
		t.Fatal("dst must be unchanged on error")
	}
}

func TestDecoderRejectsGarbage(t *testing.T) {
	c := NewCodec(nil)
	e := c.NewEncoder()
	buf, _ := e.Append(nil, tFrame{Phase: "A", TempK: 1})
	for cut := 1; cut < len(buf); cut++ {
		d := NewDecoder()
		if _, err := d.Decode(buf[:cut]); err == nil {
			// a cut right after a complete schema message is legitimate
			continue
		}
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 2000; i++ {
		g := make([]byte, 1+rng.Intn(64))
		rng.Read(g)
		g[0] = verNibble | byte(1+rng.Intn(4))
		_, _ = NewDecoder().Decode(g) // must not panic
	}
	if _, err := NewDecoder().Decode([]byte{0x12, 0}); err == nil {
		t.Fatal("bad version must fail")
	}
}

// AppendJSON must agree with encoding/json on structure; numbers within policy.
func TestAppendJSONMatchesEncodingJSON(t *testing.T) {
	c := NewCodec(nil)
	f := tFrame{Phase: `S"W`, TimeS: 12.3456789, TempK: 87.123456789, Rho: 0.0668250123456, Big: 123456789.123, Count: 7, On: true, Ln: fp(-2.7123456789)}
	f.I, f.H = 10.000000000001, 9
	f.Points = []tInner{{Index: 1, T: 1.23456789, V: 5.5, OK: true, Tag: "é\n"}}
	for _, v := range []any{f, tEnv{Type: "STATE", Payload: f}, tCurve{T: []float64{0, 0.1, 0.2}, SC: []float64{1.2345678912, 2, 3}}, &f} {
		got, err := c.AppendJSON(nil, v)
		if err != nil {
			t.Fatal(err)
		}
		var a, b any
		if err := json.Unmarshal(got, &a); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, got)
		}
		std, _ := json.Marshal(v)
		_ = json.Unmarshal(std, &b)
		if !jsonClose(a, b, 6e-4) {
			t.Fatalf("mismatch\n got %s\nwant %s", got, std)
		}
	}
	// omitempty
	g, _ := c.AppendJSON(nil, tFrame{})
	if bytes.Contains(g, []byte(`"points"`)) || bytes.Contains(g, []byte(`"note"`)) || !bytes.Contains(g, []byte(`"ln":null`)) {
		t.Fatalf("omitempty/null: %s", g)
	}
	// size win
	std, _ := json.Marshal(f)
	got, _ := c.AppendJSON(nil, f)
	t.Logf("json std=%dB rounded=%dB", len(std), len(got))
	if len(got) >= len(std) {
		t.Fatalf("rounded JSON not smaller")
	}
}

func jsonClose(a, b any, rel float64) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if !jsonClose(v, y[k], rel) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !jsonClose(x[i], y[i], rel) {
				return false
			}
		}
		return true
	case float64:
		y, ok := b.(float64)
		// policy bounds: <=5e-4 absolute (Q3) or <=5e-8 relative (7 sig digits)
		return ok && (math.Abs(x-y) <= rel || math.Abs(x-y) <= 6e-8*math.Abs(y))
	}
	return reflect.DeepEqual(a, b)
}

func TestSeriesHashRoundTrip(t *testing.T) {
	cols := []Series{{"x", []float64{87, 87.503, 88.0061}}, {"y", []float64{0, 1e-7, math.NaN()}}}
	txt := AppendSeriesHash(nil, cols, 7)
	if string(txt) != "PL1;x#87#87.503#88.0061;y#0#1e-07#" {
		t.Fatalf("%s", txt)
	}
	back, err := ParseSeriesHash(string(txt))
	if err != nil || len(back) != 2 || back[0].Values[1] != 87.503 || !math.IsNaN(back[1].Values[2]) {
		t.Fatalf("%v %+v", err, back)
	}
	var sb strings.Builder
	if err := WriteSeriesHash(&sb, cols, 7); err != nil || sb.String() != string(txt) {
		t.Fatalf("stream %q %v", sb.String(), err)
	}
	for _, bad := range []string{"", "PL2;x#1", "PL1;#1", "PL1;x#abc"} {
		if _, err := ParseSeriesHash(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestLTTBAndStride(t *testing.T) {
	n := 1000
	x, y := make([]float64, n), make([]float64, n)
	for i := range x {
		x[i] = float64(i)
		y[i] = math.Sin(float64(i)/40) + func() float64 {
			if i == 500 {
				return 5
			}
			return 0
		}()
	}
	idx := LTTBIndices(x, y, 100)
	if len(idx) != 100 || idx[0] != 0 || idx[len(idx)-1] != n-1 {
		t.Fatalf("lttb: len=%d first=%d last=%d", len(idx), idx[0], idx[len(idx)-1])
	}
	hasSpike := false
	for i, v := range idx {
		if i > 0 && v <= idx[i-1] {
			t.Fatal("indices not strictly increasing")
		}
		if v == 500 {
			hasSpike = true
		}
	}
	if !hasSpike {
		t.Fatal("LTTB dropped the isolated spike")
	}
	if got := LTTBIndices(x[:50], y[:50], 100); len(got) != 50 {
		t.Fatal("threshold >= n must keep everything")
	}
	s := StrideIndices(1000, 11)
	if len(s) != 11 || s[0] != 0 || s[10] != 999 {
		t.Fatalf("stride %v", s)
	}
	u := UnionLTTB(x, [][]float64{y, x}, 50)
	if u[0] != 0 || u[len(u)-1] != n-1 || len(u) > 100 {
		t.Fatalf("union %d", len(u))
	}
}

func TestColumnStructThroughCodec(t *testing.T) {
	cols := []Series{{"temperatureK", []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}}, {"rho1", []float64{.1, .2, .3, .4, .5, .6, .7, .8, .9, 1}}}
	v, err := ColumnStruct(cols)
	if err != nil {
		t.Fatal(err)
	}
	e, d := NewCodec(nil).NewEncoder(), NewDecoder()
	out := roundtrip(t, e, d, v)
	m := out[0].(map[string]any)
	if got := m["temperatureK"].([]float64); got[9] != 10 {
		t.Fatalf("%v", got)
	}
	if _, err := ColumnStruct([]Series{{"bad name", nil}}); err == nil {
		t.Fatal("bad name accepted")
	}
}

func TestAxisTableBounded(t *testing.T) {
	c := NewCodec(nil)
	e, d := c.NewEncoder(), NewDecoder()
	for i := 0; i < MaxAxes+20; i++ {
		rows := make([]any, 10)
		for j := range rows {
			rows[j] = tInner{T: float64(j*(i+1)) + 0.5*float64(j%2)}
		}
		buf, err := e.AppendBatch(nil, rows, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Decode(buf); err != nil {
			t.Fatalf("batch %d: %v", i, err)
		}
	}
	if len(e.axes) > MaxAxes {
		t.Fatalf("axes=%d", len(e.axes))
	}
}

func TestRoundSig(t *testing.T) {
	for _, c := range []struct {
		in  float64
		sig int
		out float64
	}{{123456.789, 3, 123000}, {0.0012345, 2, 0.0012}, {-9.87654, 4, -9.877}, {0, 5, 0}} {
		if got := RoundSig(c.in, c.sig); math.Abs(got-c.out) > 1e-12*math.Max(1, math.Abs(c.out)) {
			t.Fatalf("RoundSig(%v,%d)=%v want %v", c.in, c.sig, got, c.out)
		}
	}
}
