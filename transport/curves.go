package transport

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"physics-lab-server/simulator"
	"physics-lab-server/wire"
)

const CurvePath = "/api/v2/curves/"

func CurveHandler() http.Handler {
	return http.HandlerFunc(serveCurves)
}

type curveData struct {
	cols []wire.Series
	etag string
}

var (
	curveMu    sync.Mutex
	curveCache = map[string]*curveData{}
)

func loadCurves(lab string) (*curveData, bool) {
	curveMu.Lock()
	defer curveMu.Unlock()
	if d, ok := curveCache[lab]; ok {
		return d, true
	}
	rs, ok := simulator.Reference(lab)
	if !ok {
		return nil, false
	}
	d := &curveData{cols: []wire.Series{{Name: rs.XName, Values: rs.X}}}
	for _, s := range rs.Series {
		d.cols = append(d.cols, wire.Series{Name: s.Name, Values: s.Values})
	}
	h := sha256.New()
	var b [8]byte
	for _, c := range d.cols {
		h.Write([]byte(c.Name))
		for _, v := range c.Values {
			binary.LittleEndian.PutUint64(b[:], math.Float64bits(v))
			h.Write(b[:])
		}
	}
	d.etag = hex.EncodeToString(h.Sum(nil))[:16]
	curveCache[lab] = d
	return d, true
}

func qInt(r *http.Request, key string, def, lo, hi int) int {
	if s := r.URL.Query().Get(key); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= lo && n <= hi {
			return n
		}
	}
	return def
}

func serveCurves(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	lab := strings.Trim(strings.TrimPrefix(r.URL.Path, CurvePath), "/")
	if lab == "" {
		labs := simulator.ReferenceLabs()
		sort.Strings(labs)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"labs":["` + strings.Join(labs, `","`) + `"],"formats":["bin","hash","json"]}`))
		return
	}
	d, ok := loadCurves(lab)
	if !ok {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	format := q.Get("format")
	if format == "" {
		if strings.Contains(r.Header.Get("Accept"), wire.MediaBinary) {
			format = "bin"
		} else {
			format = "json"
		}
	}
	if format != "bin" && format != "hash" && format != "json" {
		http.Error(w, "unknown format", http.StatusBadRequest)
		return
	}
	maxPoints := qInt(r, "maxPoints", 0, 0, 1<<20)
	mode := q.Get("mode")
	sig := qInt(r, "sig", 8, 1, 17)
	chunk := qInt(r, "chunk", 512, 1, 1<<16)

	cols := d.cols
	if n := len(cols[0].Values); maxPoints > 0 && maxPoints < n {
		var idx []int
		ys := make([][]float64, 0, len(cols)-1)
		for _, c := range cols[1:] {
			ys = append(ys, c.Values)
		}
		if mode == "stride" {
			idx = wire.StrideIndices(n, maxPoints)
		} else {
			idx = wire.UnionLTTB(cols[0].Values, ys, maxPoints)
		}
		cols = make([]wire.Series, len(d.cols))
		for i, c := range d.cols {
			cols[i] = wire.Series{Name: c.Name, Values: wire.Pick(c.Values, idx)}
		}
	}

	h := w.Header()
	etag := `"` + d.etag + "-" + format + "-" + strconv.Itoa(maxPoints) + mode + strconv.Itoa(sig) + `"`
	h.Set("ETag", etag)
	h.Set("Cache-Control", "public, max-age=86400, stale-while-revalidate=604800")
	h.Add("Vary", "Accept, Accept-Encoding")
	h.Set("X-Lab", lab)
	h.Set("X-Rows", strconv.Itoa(len(cols[0].Values)))
	switch format {
	case "bin":
		h.Set("Content-Type", wire.MediaBinary)
		h.Set(wire.HeaderFormat, wire.FormatBinary)
	case "hash":
		h.Set("Content-Type", wire.MediaSeries+"; charset=utf-8")
		h.Set(wire.HeaderFormat, wire.FormatSeries)
	default:
		h.Set("Content-Type", "application/json")
		h.Set(wire.HeaderFormat, wire.FormatJSON)
	}
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	var out io.Writer = w
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		defer gz.Close()
		out = gz
	}
	if r.Method == http.MethodHead {
		return
	}

	switch format {
	case "hash":
		_ = wire.WriteSeriesHash(out, cols, sig)
	case "json":
		cs, err := wire.ColumnStruct(cols)
		if err != nil {
			http.Error(w, "internal", http.StatusInternalServerError)
			return
		}
		codec := wire.Default
		if sig != 8 {
			p := wire.DefaultPolicy()
			p.JSONSig = sig
			codec = wire.NewCodec(p)
		}
		b, _ := codec.AppendJSON(nil, cs)
		_, _ = out.Write(b)
	default:
		streamBinary(out, cols, chunk)
	}
}

func streamBinary(out io.Writer, cols []wire.Series, chunk int) {
	enc := wire.Default.NewEncoder()
	n := len(cols[0].Values)
	var buf []byte
	flusher, _ := out.(interface{ Flush() error })
	for lo := 0; lo < n; lo += chunk {
		hi := min(lo+chunk, n)
		cs, err := wire.ColumnStruct(wire.SliceSeries(cols, lo, hi))
		if err != nil {
			return
		}
		buf, err = enc.Append(buf[:0], cs)
		if err != nil {
			return
		}
		if err := wire.WriteRecord(out, buf); err != nil {
			return
		}
		if flusher != nil && hi < n {
			_ = flusher.Flush()
		}
	}
}

func WithCORS(allowed func(origin, host string) bool, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && allowed(origin, r.Host) {
			hd := w.Header()
			hd.Set("Access-Control-Allow-Origin", origin)
			hd.Add("Vary", "Origin")
			hd.Set("Access-Control-Expose-Headers", "ETag, Content-Encoding, "+wire.HeaderFormat+", X-Rows, X-Lab")
			if r.Method == http.MethodOptions {
				hd.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
				hd.Set("Access-Control-Allow-Headers", "Accept, Accept-Encoding, If-None-Match")
				hd.Set("Access-Control-Max-Age", "86400")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		} else if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.ServeHTTP(w, r)
	})
}
