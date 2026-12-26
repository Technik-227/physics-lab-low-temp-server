package transport

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"physics-lab-server/simulator"
	"physics-lab-server/wire"
)

type sent struct {
	typ        int
	data       []byte
	compressed bool
}

type fakeConn struct {
	msgs []sent
	comp bool
}

func (c *fakeConn) WriteMessage(t int, d []byte) error {
	c.msgs = append(c.msgs, sent{t, append([]byte(nil), d...), c.comp})
	return nil
}
func (c *fakeConn) SetWriteDeadline(time.Time) error { return nil }
func (c *fakeConn) EnableWriteCompression(b bool)    { c.comp = b }

type drainer interface{ DrainEvents() []any }
type flusher interface{ FlushCommands() (any, bool) }

type step struct {
	frame  any
	events []any
}

func capture(sim simulator.LabSimulator, cmds []string, ticks int) []step {
	var out []step
	for _, c := range cmds {
		var h struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(c), &h)
		sim.HandleMessage(h.Type, json.RawMessage(c))
		var st step
		if f, ok := sim.(flusher); ok {
			if fr, send := f.FlushCommands(); send {
				st.frame = fr
			}
		}
		if d, ok := sim.(drainer); ok {
			st.events = d.DrainEvents()
		}
		out = append(out, st)
	}
	for i := 0; i < ticks; i++ {
		var st step
		if fr, send := sim.Tick(1.0 / 60); send {
			st.frame = fr
		}
		if d, ok := sim.(drainer); ok {
			st.events = d.DrainEvents()
		}
		out = append(out, st)
	}
	return out
}

type scenario struct {
	name  string
	mk    func() simulator.LabSimulator
	cmds  []string
	ticks int
}

var scenarios = []scenario{
	{"field-sweep", simulator.NewFieldSimulator, []string{`{"type":"CMD_START_SWEEP","fieldOe":15000,"angleDeg":30,"rateKmin":300}`}, 700},
	{"field-curves", simulator.NewFieldSimulator, []string{`{"type":"CMD_LOAD_CURVE","fieldOe":15000,"anglesDeg":[0,5,10,20,30,45,60,90]}`, `{"type":"CMD_LOAD_CURVE","anglesDeg":[0,90],"stepK":0.25,"fromK":80,"toK":140}`}, 30},
	{"schubnikov", func() simulator.LabSimulator { return simulator.NewSchubnikovSimulator() }, []string{`{"type":"CMD_SET_FIELD","payload":{"fieldH":9},"seq":1}`, `{"type":"CMD_START_SWEEP","payload":{"curve":3,"mode":"continuous"},"seq":2}`}, 2400},
	{"thermal", simulator.NewThermalSimulator, []string{`{"type":"CMD_GET_CURVE","seq":1}`, `{"type":"CMD_START_SWEEP","payload":{"curve":1,"mode":"continuous"},"seq":2}`}, 2200},
	{"pressure", simulator.NewPressureSimulator, []string{`{"type":"SET_PRESSURE","pressureKbar":12.5}`, `{"type":"START_SWEEP","fromK":150,"toK":4.2,"rateKmin":600}`}, 500},
	{"yprbco", simulator.NewYPrBCOSimulator, []string{`{"type":"CMD_START_SWEEP","sampleIndex":3,"fromK":120,"toK":40,"rateKmin":600}`}, 500},
	{"fluctuation", simulator.NewFluctuationSimulator, []string{`{"type":"CMD_START_SWEEP","sampleIndex":2,"fromK":120,"toK":40,"rateKmin":600}`}, 500},
}

func within(key string, got, want float64, pol *wire.Policy) bool {
	fp := pol.Lookup(key)
	if fp.Enc == wire.EncQ {
		return math.Abs(got-want) <= 0.5*math.Pow(10, -float64(fp.Decimals))+1e-9*math.Abs(want)
	}
	if fp.Enc == wire.EncF64 {
		return got == want
	}
	return math.Abs(got-want) <= 6.1e-8*math.Abs(want)+1e-300
}

func compare(path, key string, got, want any, pol *wire.Policy, intKeys map[string]bool) error {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: got %T want object", path, got)
		}
		for k, wv := range w {
			gv, present := g[k]
			if !present {
				return fmt.Errorf("%s.%s missing", path, k)
			}
			if err := compare(path+"."+k, k, gv, wv, pol, intKeys); err != nil {
				return err
			}
		}
		for k := range g {
			if _, ok := w[k]; !ok && g[k] != nil {
				return fmt.Errorf("%s.%s extra (=%v)", path, k, g[k])
			}
		}
	case []any:
		var gs []any
		switch g := got.(type) {
		case []any:
			gs = g
		case []map[string]any:
			for _, m := range g {
				gs = append(gs, m)
			}
		case []float64:
			for _, f := range g {
				gs = append(gs, f)
			}
		default:
			return fmt.Errorf("%s: got %T want array", path, got)
		}
		if len(gs) != len(w) {
			return fmt.Errorf("%s: len %d want %d", path, len(gs), len(w))
		}
		for i := range w {
			if err := compare(fmt.Sprintf("%s[%d]", path, i), key, gs[i], w[i], pol, intKeys); err != nil {
				return err
			}
		}
	case float64:
		g, ok := got.(float64)
		if !ok {
			return fmt.Errorf("%s: got %T(%v) want number", path, got, got)
		}
		if intKeys[key] {
			if g != w {
				return fmt.Errorf("%s: %v != %v", path, g, w)
			}
		} else if !within(key, g, w, pol) {
			return fmt.Errorf("%s: %v vs %v exceeds policy bound", path, g, w)
		}
	case nil:
		if got != nil {
			return fmt.Errorf("%s: got %v want null", path, got)
		}
	default:
		if fmt.Sprint(got) != fmt.Sprint(want) {
			return fmt.Errorf("%s: %v != %v", path, got, want)
		}
	}
	return nil
}

func flatten(msgs []any) []any {
	var out []any
	for _, m := range msgs {
		if b, ok := m.(wire.Batch); ok {
			for _, r := range b.Rows {
				out = append(out, r)
			}
		} else {
			out = append(out, m)
		}
	}
	return out
}

func feed(w *Writer, steps []step) (n int, err error) {
	for _, st := range steps {
		if st.frame != nil {
			if err = w.Send(st.frame); err != nil {
				return
			}
			n++
		}
		if err = w.SendEvents(st.events); err != nil {
			return
		}
		n += len(st.events)
	}
	return
}

func baselineJSON(steps []step) []any {
	var out []any
	enc := func(v any) {
		b, _ := json.Marshal(v)
		var m any
		_ = json.Unmarshal(b, &m)
		out = append(out, m)
	}
	for _, st := range steps {
		if st.frame != nil {
			enc(st.frame)
		}
		for _, e := range st.events {
			enc(e)
		}
	}
	return out
}

var intKeys = map[string]bool{"seq": true, "index": true, "curve": true, "registered": true, "totalPoints": true,
	"ack": true, "sampleIndex": true}

func TestBinaryMatchesJSONForEverySimulator(t *testing.T) {
	cfg := DefaultConfig()
	cfg.IdleFrameDiv = 1
	pol := cfg.Codec.Policy()
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			steps := capture(sc.mk(), sc.cmds, sc.ticks)
			want := baselineJSON(steps)

			fc := &fakeConn{}
			w := NewWriter(fc, FormatBinary, cfg)
			if _, err := feed(w, steps); err != nil {
				t.Fatal(err)
			}
			dec := wire.NewDecoder()
			var got []any
			var bin, jsonBytes int
			for _, m := range fc.msgs {
				if m.typ != BinaryMessage {
					t.Fatalf("unexpected text fallback: %s", m.data)
				}
				bin += len(m.data)
				out, err := dec.Decode(m.data)
				if err != nil {
					t.Fatalf("decode: %v", err)
				}
				got = append(got, out...)
			}
			got = flatten(got)
			for _, m := range want {
				b, _ := json.Marshal(m)
				jsonBytes += len(b)
			}
			if len(got) != len(want) {
				t.Fatalf("messages %d want %d", len(got), len(want))
			}
			for i := range want {
				if err := compare(fmt.Sprintf("msg%d", i), "", got[i], want[i], pol, intKeys); err != nil {
					t.Fatalf("%v\n got  %v\n want %v", err, got[i], want[i])
				}
			}
			t.Logf("%-13s msgs=%5d json=%8dB binary=%7dB (%.1f%% smaller) ws-frames=%d",
				sc.name, len(want), jsonBytes, bin, 100*(1-float64(bin)/float64(jsonBytes)), len(fc.msgs))
		})
	}
}

func TestLegacyJSONPathStaysCompatible(t *testing.T) {
	cfg := DefaultConfig()
	pol := cfg.Codec.Policy()
	for _, sc := range scenarios {
		steps := capture(sc.mk(), sc.cmds, min(sc.ticks, 400))
		want := baselineJSON(steps)
		fc := &fakeConn{}
		w := NewWriter(fc, FormatJSON, cfg)
		if _, err := feed(w, steps); err != nil {
			t.Fatal(err)
		}
		if len(fc.msgs) != len(want) {
			t.Fatalf("%s: %d messages want %d (legacy path must not batch)", sc.name, len(fc.msgs), len(want))
		}
		for i, m := range fc.msgs {
			if m.typ != TextMessage {
				t.Fatal("legacy path must send text frames")
			}
			var got any
			if err := json.Unmarshal(m.data, &got); err != nil {
				t.Fatalf("%s msg %d invalid JSON: %v", sc.name, i, err)
			}
			if err := compare(fmt.Sprintf("%s#%d", sc.name, i), "", got, want[i], pol, intKeys); err != nil {
				t.Fatal(err)
			}
		}
	}
	cfg.ExactJSON = true
	steps := capture(simulator.NewFieldSimulator(), nil, 5)
	fc := &fakeConn{}
	w := NewWriter(fc, FormatJSON, cfg)
	_, _ = feed(w, steps)
	std, _ := json.Marshal(steps[0].frame)
	if !bytes.Equal(fc.msgs[0].data, std) {
		t.Fatal("ExactJSON differs from encoding/json")
	}
}

func TestIdleDecimationAndRecovery(t *testing.T) {
	cfg := DefaultConfig()
	sim := simulator.NewFieldSimulator()
	steps := capture(sim, nil, 120)
	fc := &fakeConn{}
	w := NewWriter(fc, FormatBinary, cfg)
	if _, err := feed(w, steps); err != nil {
		t.Fatal(err)
	}
	if len(fc.msgs) != 20+1-1 && len(fc.msgs) != 20 {
		t.Fatalf("idle frames sent = %d, want 20", len(fc.msgs))
	}

	fc.msgs = nil
	more := capture(sim, []string{`{"type":"CMD_SET_TEMPERATURE","targetTK":100}`}, 60)
	if _, err := feed(w, more); err != nil {
		t.Fatal(err)
	}
	if len(fc.msgs) != 60 {
		t.Fatalf("MANUAL frames sent = %d, want 60", len(fc.msgs))
	}

	fc2 := &fakeConn{}
	w2 := NewWriter(fc2, FormatJSON, cfg)
	_, _ = feed(w2, steps)
	if len(fc2.msgs) != 120 {
		t.Fatalf("legacy sent %d", len(fc2.msgs))
	}
}

func TestLoadCurveIsBatchedAndChunked(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ChunkRows = 100
	steps := capture(simulator.NewFieldSimulator(),
		[]string{`{"type":"CMD_LOAD_CURVE","fromK":80,"toK":140,"stepK":0.25,"anglesDeg":[0,5,10,20,30,45,60,90]}`}, 0)
	rows := len(steps[0].events)
	fc := &fakeConn{}
	w := NewWriter(fc, FormatBinary, cfg)
	if _, err := feed(w, steps); err != nil {
		t.Fatal(err)
	}
	wantMsgs := (rows + 99) / 100
	if len(fc.msgs) != wantMsgs {
		t.Fatalf("ws messages = %d for %d rows, want %d", len(fc.msgs), rows, wantMsgs)
	}
	dec := wire.NewDecoder()
	total, last := 0, -1
	for i, m := range fc.msgs {
		out, err := dec.Decode(m.data)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range out {
			if b, ok := o.(wire.Batch); ok {
				if b.Part != i || b.Parts != wantMsgs {
					t.Fatalf("part %d/%d, want %d/%d", b.Part, b.Parts, i, wantMsgs)
				}
				total += len(b.Rows)
				last = int(b.Rows[len(b.Rows)-1]["seq"].(float64))
			}
		}
	}
	if total != rows || last != rows {
		t.Fatalf("rows=%d last seq=%d want %d", total, last, rows)
	}
	var jsonBytes, bin int
	for _, e := range steps[0].events {
		b, _ := json.Marshal(e)
		jsonBytes += len(b)
	}
	for _, m := range fc.msgs {
		bin += len(m.data)
	}
	t.Logf("LOAD_CURVE x8 angles: %d rows json=%dB binary=%dB", rows, jsonBytes, bin)
}

type badDTO struct{ M map[string]int }

func TestFallbackToJSONForUnsupportedDTO(t *testing.T) {
	fc := &fakeConn{}
	w := NewWriter(fc, FormatBinary, DefaultConfig())
	if err := w.Send(badDTO{M: map[string]int{"a": 1}}); err != nil {
		t.Fatal(err)
	}
	if fc.msgs[0].typ != TextMessage || string(fc.msgs[0].data) != `{"M":{"a":1}}` {
		t.Fatalf("fallback: %+v", fc.msgs[0])
	}
}

func TestCompressionOnlyForLargeMessages(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CompressMinBytes = 1024
	fc := &fakeConn{}
	w := NewWriter(fc, FormatJSON, cfg)
	_ = w.Send(simulator.FieldFrame{Phase: "IDLE"})
	_ = w.Send(struct{ Msg string }{strings.Repeat("x", 4000)})
	if fc.msgs[0].compressed || !fc.msgs[1].compressed {
		t.Fatalf("compress flags %v %v", fc.msgs[0].compressed, fc.msgs[1].compressed)
	}
	cfg.CompressMinBytes = 0
	fc = &fakeConn{}
	w = NewWriter(fc, FormatJSON, cfg)
	_ = w.Send(struct{ Msg string }{strings.Repeat("x", 4000)})
	if fc.msgs[0].compressed {
		t.Fatal("compression must be off at 0")
	}
}

func TestBufferRetentionBounded(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RetainBuf = 8192
	fc := &fakeConn{}
	w := NewWriter(fc, FormatJSON, cfg)
	_ = w.Send(struct{ Msg string }{strings.Repeat("x", 1<<20)})
	if cap(w.buf) > cfg.RetainBuf {
		t.Fatalf("retained %d bytes", cap(w.buf))
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{"WS_COMPRESS_MIN_BYTES": "0", "IDLE_FRAME_DIV": "3", "BATCH_CHUNK_ROWS": "64", "JSON_SIG_DIGITS": "5"}
	c := ConfigFromEnv(func(k string) string { return env[k] })
	if c.CompressMinBytes != 0 || c.IdleFrameDiv != 3 || c.ChunkRows != 64 || c.Codec.Policy().JSONSig != 5 || c.ExactJSON {
		t.Fatalf("%+v", c)
	}
	env["JSON_SIG_DIGITS"] = "0"
	env["IDLE_FRAME_DIV"] = "garbage"
	c = ConfigFromEnv(func(k string) string { return env[k] })
	if !c.ExactJSON || c.IdleFrameDiv != 6 {
		t.Fatalf("%+v", c)
	}
}

func get(t *testing.T, h http.Handler, url string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", url, nil)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func gunzip(t *testing.T, rec *httptest.ResponseRecorder) []byte {
	t.Helper()
	if rec.Header().Get("Content-Encoding") != "gzip" {
		return rec.Body.Bytes()
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCurveEndpointFormats(t *testing.T) {
	h := CurveHandler()
	ref, _ := simulator.Reference("field")

	rec := get(t, h, CurvePath+"field?format=bin&chunk=40", map[string]string{"Accept-Encoding": "gzip"})
	if rec.Code != 200 || rec.Header().Get(wire.HeaderFormat) != wire.FormatBinary || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	body := gunzip(t, rec)
	recs, err := wire.SplitRecords(body)
	if err != nil || len(recs) != 3 {
		t.Fatalf("records=%d err=%v", len(recs), err)
	}
	dec := wire.NewDecoder()
	var xs []float64
	var lastRho []float64
	for _, r := range recs {
		out, err := dec.Decode(r)
		if err != nil {
			t.Fatal(err)
		}
		m := out[0].(map[string]any)
		xs = append(xs, m["temperatureK"].([]float64)...)
		lastRho = append(lastRho, m["rhoH15kOe_a90"].([]float64)...)
	}
	if len(xs) != 100 || len(lastRho) != 100 {
		t.Fatalf("rows %d %d", len(xs), len(lastRho))
	}
	for i := range xs {
		if math.Abs(xs[i]-ref.X[i]) > 5e-5 {
			t.Fatalf("x[%d]", i)
		}
		w := ref.Series[8].Values[i]
		if math.Abs(lastRho[i]-w) > 6.1e-8*math.Abs(w) {
			t.Fatalf("rho[%d] %v vs %v", i, lastRho[i], w)
		}
	}

	etag := rec.Header().Get("ETag")
	if rec2 := get(t, h, CurvePath+"field?format=bin&chunk=40", map[string]string{"If-None-Match": etag}); rec2.Code != 304 {
		t.Fatalf("etag revalidation %d", rec2.Code)
	}

	rec = get(t, h, CurvePath+"thermal?format=hash&sig=7", nil)
	cols, err := wire.ParseSeriesHash(rec.Body.String())
	if err != nil || len(cols) != 3 || len(cols[0].Values) != 100 || rec.Header().Get(wire.HeaderFormat) != wire.FormatSeries {
		t.Fatalf("%v %d", err, len(cols))
	}

	rec = get(t, h, CurvePath+"schubnikov?format=json&maxPoints=30", nil)
	var obj map[string][]float64
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil {
		t.Fatal(err)
	}
	x := obj["temperatureK"]
	if len(x) < 30 || len(x) > 240 || x[0] != 0 || math.Abs(x[len(x)-1]-300) > 1e-3 {
		t.Fatalf("lttb x len=%d", len(x))
	}
	for k, v := range obj {
		if len(v) != len(x) {
			t.Fatalf("column %s has %d rows, x has %d", k, len(v), len(x))
		}
	}

	rec = get(t, h, CurvePath+"schubnikov?format=json&maxPoints=10&mode=stride", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &obj)
	if len(obj["temperatureK"]) != 10 {
		t.Fatalf("stride rows %d", len(obj["temperatureK"]))
	}

	if get(t, h, CurvePath+"nope", nil).Code != 404 || get(t, h, CurvePath+"field?format=xml", nil).Code != 400 {
		t.Fatal("error handling")
	}
	if get(t, h, CurvePath, nil).Code != 200 {
		t.Fatal("index")
	}
}

func TestCORS(t *testing.T) {
	allow := func(origin, host string) bool { return origin == "https://lab.example.com" }
	h := WithCORS(allow, CurveHandler())
	rec := get(t, h, CurvePath+"thermal", map[string]string{"Origin": "https://lab.example.com"})
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://lab.example.com" ||
		!strings.Contains(rec.Header().Get("Access-Control-Expose-Headers"), "X-Wire-Format") {
		t.Fatalf("%v", rec.Header())
	}
	rec = get(t, h, CurvePath+"thermal", map[string]string{"Origin": "https://evil.example"})
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("disallowed origin got CORS headers")
	}
	r := httptest.NewRequest("OPTIONS", CurvePath+"thermal", nil)
	r.Header.Set("Origin", "https://lab.example.com")
	pre := httptest.NewRecorder()
	h.ServeHTTP(pre, r)
	if pre.Code != 204 || pre.Header().Get("Access-Control-Allow-Methods") == "" {
		t.Fatalf("preflight %d", pre.Code)
	}
}

func TestStreamBinaryMemoryIsBounded(t *testing.T) {
	per := func(n int) (bytesPerChunk, allocsPerChunk float64) {
		x, y := make([]float64, n), make([]float64, n)
		for i := range x {
			x[i], y[i] = float64(i)*0.001, math.Sin(float64(i)*0.001)
		}
		cols := []wire.Series{{Name: "temperatureK", Values: x}, {Name: "rho", Values: y}}
		cw := &countWriter{}
		var m0, m1 runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m0)
		streamBinary(cw, cols, 512)
		runtime.ReadMemStats(&m1)
		chunks := float64((n + 511) / 512)
		return float64(m1.TotalAlloc-m0.TotalAlloc) / chunks, float64(m1.Mallocs-m0.Mallocs) / chunks
	}
	b1, a1 := per(100_000)
	b2, a2 := per(1_000_000)
	t.Logf("per 512-row chunk: %.0f B, %.1f allocs (100k rows) vs %.0f B, %.1f allocs (1M rows)", b1, a1, b2, a2)
	if b2 > 64<<10 || b2 > 1.5*b1 || a2 > 40 {
		t.Fatalf("allocation per chunk grows with dataset size: %.0f B / %.1f allocs", b2, a2)
	}
}

type countWriter struct{ n int }

func (c *countWriter) Write(p []byte) (int, error) { c.n += len(p); return len(p), nil }
