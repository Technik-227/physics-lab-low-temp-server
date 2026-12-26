package transport

import (
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
	"time"

	"physics-lab-server/internal/audit"
	"physics-lab-server/simulator"
	"physics-lab-server/wire"
)

func gzLen(b []byte) int {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	_, _ = zw.Write(b)
	_ = zw.Close()
	return buf.Len()
}

func frames(sc audit.Scenario) []any {
	var out []any
	for _, st := range sc.Capture() {
		if st.Frame != nil {
			out = append(out, st.Frame)
		}
	}
	return out
}

func pick(name string) audit.Scenario {
	for _, s := range audit.Scenarios() {
		if strings.Contains(s.Name, name) {
			return s
		}
	}
	panic(name)
}

func BenchmarkTelemetryFrame(b *testing.B) {
	for _, name := range []string{"lab4 field: default sweep", "lab1 schubnikov: full sweep", "lab2 thermal: GET_CURVE", "pressure (hydraulic): sweep"} {
		fs := frames(pick(name))
		short := strings.Fields(name)[1]
		if strings.HasPrefix(name, "pressure") {
			short = "pressure"
		}
		b.Run(short+"/json_std", func(b *testing.B) {
			var buf []byte
			var n int
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				buf, _ = wire.AppendStdJSON(buf[:0], fs[i%len(fs)])
				n += len(buf)
			}
			b.ReportMetric(float64(n)/float64(b.N), "B/frame")
		})
		b.Run(short+"/json_rounded", func(b *testing.B) {
			var buf []byte
			var n int
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				buf, _ = wire.Default.AppendJSON(buf[:0], fs[i%len(fs)])
				n += len(buf)
			}
			b.ReportMetric(float64(n)/float64(b.N), "B/frame")
		})
		b.Run(short+"/binary_v2", func(b *testing.B) {
			enc := wire.Default.NewEncoder()
			var buf []byte
			var n int
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				buf, _ = enc.Append(buf[:0], fs[i%len(fs)])
				n += len(buf)
			}
			b.ReportMetric(float64(n)/float64(b.N), "B/frame")
		})
	}
}

func BenchmarkReferenceDataset(b *testing.B) {
	for _, lab := range simulator.ReferenceLabs() {
		rs, _ := simulator.Reference(lab)
		cols := []wire.Series{{Name: rs.XName, Values: rs.X}}
		for _, s := range rs.Series {
			cols = append(cols, wire.Series{Name: s.Name, Values: s.Values})
		}
		cs, _ := wire.ColumnStruct(cols)
		type variant struct {
			name string
			enc  func(dst []byte) []byte
		}
		vs := []variant{
			{"json_std", func(d []byte) []byte { d, _ = wire.AppendStdJSON(d, cs); return d }},
			{"json_rounded", func(d []byte) []byte { d, _ = wire.Default.AppendJSON(d, cs); return d }},
			{"hash_sig8", func(d []byte) []byte { return wire.AppendSeriesHash(d, cols, 8) }},
			{"binary_v2", func(d []byte) []byte { d, _ = wire.Default.NewEncoder().Append(d, cs); return d }},
		}
		for _, v := range vs {
			b.Run(lab+"/"+v.name, func(b *testing.B) {
				var buf []byte
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					buf = v.enc(buf[:0])
				}
				b.ReportMetric(float64(len(buf)), "raw_B")
				b.ReportMetric(float64(gzLen(buf)), "gzip_B")
			})
		}
	}
}

func BenchmarkLoadCurveBatch(b *testing.B) {
	steps := pick("LOAD_CURVE 8 angles").Capture()
	var evts []any
	for _, s := range steps {
		evts = append(evts, s.Events...)
	}
	for _, f := range []Format{FormatJSON, FormatBinary} {
		b.Run(f.String(), func(b *testing.B) {
			c := &sinkConn{}
			cfg := DefaultConfig()
			cfg.ExactJSON = true
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				c.n = 0
				w := NewWriter(c, f, cfg)
				_ = w.SendEvents(evts)
			}
			b.ReportMetric(float64(c.n), "wire_B")
		})
	}
}

type sinkConn struct{ n int }

func (c *sinkConn) WriteMessage(_ int, d []byte) error { c.n += len(d); return nil }
func (c *sinkConn) SetWriteDeadline(time.Time) error   { return nil }
func (c *sinkConn) EnableWriteCompression(bool)        {}
