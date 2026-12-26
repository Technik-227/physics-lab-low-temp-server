// Command payloadaudit replays the labs' sessions through the real simulators
// and reports, per scenario, the bytes the server writes under every wire
// format:
//
//	json      legacy protocol, encoding/json (what main.go sent before)
//	json+z    the same, deflate-compressed per message (permessage-deflate, no context takeover)
//	json-r    legacy protocol with precision clamping (JSON_SIG_DIGITS=8)
//	v2        physlab.v2 binary, default idle decimation (IDLE_FRAME_DIV=6)
//	v2+z      v2 with per-message deflate for messages >= 1 KiB (the default)
//
// It also writes fixtures for the JS decoder tests and benchmarks.
//
//	go run ./cmd/payloadaudit                       # markdown table on stdout
//	go run ./cmd/payloadaudit -fixtures ./lab_connectors/testdata
package main

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"physics-lab-server/internal/audit"
	"physics-lab-server/simulator"
	"physics-lab-server/transport"
	"physics-lab-server/wire"
)

type memConn struct{ msgs [][]byte }

func (c *memConn) WriteMessage(_ int, d []byte) error {
	c.msgs = append(c.msgs, append([]byte(nil), d...))
	return nil
}
func (c *memConn) SetWriteDeadline(time.Time) error { return nil }
func (c *memConn) EnableWriteCompression(bool)      {}

func deflated(msgs [][]byte, min int) (total int) {
	var buf bytes.Buffer
	zw, _ := flate.NewWriter(&buf, flate.BestSpeed)
	for _, m := range msgs {
		if len(m) < min {
			total += len(m)
			continue
		}
		buf.Reset()
		zw.Reset(&buf)
		_, _ = zw.Write(m)
		_ = zw.Close()
		total += min2(buf.Len(), len(m))
	}
	return
}

func min2(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func streamGzip(msgs [][]byte) int {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	for _, m := range msgs {
		_, _ = zw.Write(m)
		_ = zw.Flush()
	}
	_ = zw.Close()
	return buf.Len()
}

func sum(msgs [][]byte) (n int) {
	for _, m := range msgs {
		n += len(m)
	}
	return
}

func run(steps []audit.Step, f transport.Format, cfg transport.Config) [][]byte {
	c := &memConn{}
	w := transport.NewWriter(c, f, cfg)
	for _, st := range steps {
		if st.Frame != nil {
			_ = w.Send(st.Frame)
		}
		_ = w.SendEvents(st.Events)
	}
	return c.msgs
}

var slug = regexp.MustCompile(`[^a-z0-9]+`)

func main() {
	fixtures := flag.String("fixtures", "", "write JS test fixtures to this directory")
	maxMsgs := flag.Int("maxmsgs", 0, "limit fixtures to the first N websocket messages per scenario (0 = all)")
	flag.Parse()

	exact := transport.DefaultConfig()
	exact.ExactJSON = true
	exact.CompressMinBytes = 0
	rounded := transport.DefaultConfig()
	v2 := transport.DefaultConfig()
	v2strict := transport.DefaultConfig()
	v2strict.IdleFrameDiv = 1

	fmt.Println("| scenario | route | msgs (json) | json | json+z | json-r | v2 | v2+z | v2 vs json | JSON MB/h if sustained | v2 MB/h |")
	fmt.Println("|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, sc := range audit.Scenarios() {
		steps := sc.Capture()
		base := run(steps, transport.FormatJSON, exact)
		jr := run(steps, transport.FormatJSON, rounded)
		b2 := run(steps, transport.FormatBinary, v2)
		jb, jz, jrb, vb, vz := sum(base), deflated(base, 1), sum(jr), sum(b2), deflated(b2, 1024)
		perHour := ""
		perHour2 := ""
		if strings.Contains(sc.Name, "60 s") {
			perHour = fmt.Sprintf("%.1f", float64(jb)*60/1e6)
			perHour2 = fmt.Sprintf("%.2f", float64(vb)*60/1e6)
		}
		fmt.Printf("| %s | %s | %d | %s | %s | %s | %s | %s | %s | %s | %s |\n",
			sc.Name, sc.Route, len(base), kb(jb), kb(jz), kb(jrb), kb(vb), kb(vz),
			delta(jb, vz), perHour, perHour2)

		if *fixtures != "" {
			writeFixture(*fixtures, sc, steps, base, run(steps, transport.FormatBinary, v2strict), *maxMsgs)
		}
	}
	if *fixtures != "" {
		writeReference(*fixtures)
		writeLTTB(*fixtures)
	}
}

// writeLTTB stores a deterministic series and the indices Go selects, so the JS
// port can be checked for exact parity.
func writeLTTB(dir string) {
	n := 500
	x, y := make([]float64, n), make([]float64, n)
	for i := range x {
		x[i] = float64(i) * 0.5
		y[i] = math.Sin(float64(i)/17) + 0.3*math.Sin(float64(i)/3)
	}
	b, _ := json.Marshal(map[string]any{"x": x, "y": y, "threshold": 60, "indices": wire.LTTBIndices(x, y, 60)})
	must(os.WriteFile(filepath.Join(dir, "lttb.json"), b, 0o644))
}

func delta(base, now int) string {
	d := 100 * (float64(now)/float64(base) - 1)
	if d > 0 {
		return fmt.Sprintf("+%.0f%% (one-time schema)", d)
	}
	return fmt.Sprintf("%.1f%%", d)
}

func kb(n int) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%.2f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f KB", float64(n)/1024)
}

// writeFixture stores, per scenario: the binary WS messages (u32 length
// prefixed), the Go-decoded expectation, and the legacy JSON messages (one per
// line) so the JS tests/benchmarks compare like with like.
func writeFixture(dir string, sc audit.Scenario, steps []audit.Step, legacy, bin [][]byte, maxMsgs int) {
	if maxMsgs > 0 {
		if len(bin) > maxMsgs {
			bin = bin[:maxMsgs]
		}
		if len(legacy) > maxMsgs {
			legacy = legacy[:maxMsgs]
		}
	}
	name := strings.Trim(slug.ReplaceAllString(strings.ToLower(sc.Name), "_"), "_")
	_ = os.MkdirAll(dir, 0o755)
	var raw, lines bytes.Buffer
	dec := wire.NewDecoder()
	var expected []any
	for _, m := range bin {
		var l [4]byte
		binary.LittleEndian.PutUint32(l[:], uint32(len(m)))
		raw.Write(l[:])
		raw.Write(m)
		out, err := dec.Decode(m)
		if err != nil {
			fmt.Fprintln(os.Stderr, "decode:", err)
			os.Exit(1)
		}
		for _, o := range out {
			if b, ok := o.(wire.Batch); ok {
				for _, r := range b.Rows {
					expected = append(expected, r)
				}
			} else {
				expected = append(expected, o)
			}
		}
	}
	for _, m := range legacy {
		lines.Write(m)
		lines.WriteByte('\n')
	}
	exp, _ := json.Marshal(expected)
	must(os.WriteFile(filepath.Join(dir, name+".v2.bin"), raw.Bytes(), 0o644))
	must(os.WriteFile(filepath.Join(dir, name+".expected.json"), exp, 0o644))
	must(os.WriteFile(filepath.Join(dir, name+".legacy.ndjson"), lines.Bytes(), 0o644))
}

// writeReference stores each reference dataset in all three HTTP formats.
func writeReference(dir string) {
	for _, lab := range simulator.ReferenceLabs() {
		rs, _ := simulator.Reference(lab)
		cols := []wire.Series{{Name: rs.XName, Values: rs.X}}
		for _, s := range rs.Series {
			cols = append(cols, wire.Series{Name: s.Name, Values: s.Values})
		}
		cs, _ := wire.ColumnStruct(cols)
		j, _ := wire.Default.AppendJSON(nil, cs)
		std, _ := wire.AppendStdJSON(nil, cs)
		must(os.WriteFile(filepath.Join(dir, "ref_"+lab+".json"), j, 0o644))
		must(os.WriteFile(filepath.Join(dir, "ref_"+lab+".std.json"), std, 0o644))
		must(os.WriteFile(filepath.Join(dir, "ref_"+lab+".hash"), wire.AppendSeriesHash(nil, cols, 8), 0o644))
		var body bytes.Buffer
		enc := wire.Default.NewEncoder()
		msg, _ := enc.Append(nil, cs)
		must(wire.WriteRecord(&body, msg))
		must(os.WriteFile(filepath.Join(dir, "ref_"+lab+".v2.bin"), body.Bytes(), 0o644))
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
