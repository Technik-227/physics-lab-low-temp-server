package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

type Batch struct {
	Part, Parts int
	Rows        []map[string]any
}

type dfield struct {
	name  string
	kind  fkind
	enc   NumEnc
	dec   uint8
	scale float64
	child uint32
}

type dschema struct {
	name   string
	fields []dfield
}

type Decoder struct {
	schemas map[uint32]*dschema
	state   map[uint32][]slot
	strs    []string
	axes    [][]float64
}

func NewDecoder() *Decoder {
	return &Decoder{schemas: map[uint32]*dschema{}, state: map[uint32][]slot{}}
}

const maxRows = 1 << 20

var errShort = errors.New("wire: truncated message")

type reader struct {
	b   []byte
	off int
	err error
}

func (r *reader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}
func (r *reader) u8() byte {
	if r.off >= len(r.b) {
		r.fail(errShort)
		return 0
	}
	v := r.b[r.off]
	r.off++
	return v
}
func (r *reader) uvar() uint64 {
	v, n := binary.Uvarint(r.b[min(r.off, len(r.b)):])
	if n <= 0 {
		r.fail(errShort)
		return 0
	}
	r.off += n
	return v
}
func (r *reader) zig() int64 {
	u := r.uvar()
	return int64(u>>1) ^ -int64(u&1)
}
func (r *reader) take(n int) []byte {
	if n < 0 || r.off+n > len(r.b) {
		r.fail(errShort)
		return nil
	}
	v := r.b[r.off : r.off+n]
	r.off += n
	return v
}
func (r *reader) f32() float64 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return float64(math.Float32frombits(binary.LittleEndian.Uint32(b)))
}
func (r *reader) f64() float64 {
	b := r.take(8)
	if b == nil {
		return 0
	}
	return math.Float64frombits(binary.LittleEndian.Uint64(b))
}
func (r *reader) str() string { return string(r.take(int(r.uvar()))) }
func (r *reader) align(a int) {
	for r.off%a != 0 && r.err == nil {
		r.off++
	}
}

func (d *Decoder) Decode(buf []byte) ([]any, error) {
	r := &reader{b: buf}
	var out []any
	for r.off < len(buf) && r.err == nil {
		hdr := r.u8()
		if hdr&0xF0 != verNibble {
			return out, fmt.Errorf("wire: bad version/kind byte 0x%02x", hdr)
		}
		switch hdr & 0x0F {
		case kindSchema:
			d.readSchema(r)
		case kindFrame:
			if m := d.readFrame(r); r.err == nil {
				out = append(out, m)
			}
		case kindBatch:
			if b := d.readBatch(r); r.err == nil {
				out = append(out, b)
			}
		case kindEnv:
			typ := d.readStr(r)
			key := d.readStr(r)
			if r.u8() != verNibble|kindFrame {
				r.fail(errors.New("wire: envelope must wrap a frame"))
				break
			}
			if m := d.readFrame(r); r.err == nil {
				out = append(out, map[string]any{"type": typ, key: m})
			}
		default:
			return out, fmt.Errorf("wire: unknown message kind %d", hdr&0x0F)
		}
	}
	return out, r.err
}

func (d *Decoder) readStr(r *reader) string {
	v := r.uvar()
	if v == 0 {
		s := r.str()
		d.strs = append(d.strs, s)
		return s
	}
	if int(v-1) >= len(d.strs) {
		r.fail(errors.New("wire: bad string reference"))
		return ""
	}
	return d.strs[v-1]
}

func (d *Decoder) readSchema(r *reader) {
	id := uint32(r.uvar())
	s := &dschema{name: r.str()}
	n := int(r.uvar())
	for i := 0; i < n && r.err == nil; i++ {
		f := dfield{name: r.str(), kind: fkind(r.u8()), enc: NumEnc(r.u8()), dec: r.u8()}
		if f.enc == EncQ {
			f.scale = pow10(f.dec)
		}
		if f.kind == fkStructArr {
			f.child = uint32(r.uvar())
		}
		s.fields = append(s.fields, f)
	}
	if r.err == nil {
		d.schemas[id] = s
		d.state[id] = make([]slot, len(s.fields))
	}
}

func (d *Decoder) readFrame(r *reader) map[string]any {
	id := uint32(r.uvar())
	sch := d.schemas[id]
	if sch == nil {
		r.fail(fmt.Errorf("wire: unknown schema %d", id))
		return nil
	}
	bm := r.take((len(sch.fields) + 7) / 8)
	if r.err != nil {
		return nil
	}
	st := d.state[id]
	obj := make(map[string]any, len(sch.fields))
	for i := range sch.fields {
		f := &sch.fields[i]
		set := bm[i>>3]>>(uint(i)&7)&1 == 1
		if f.kind == fkStructArr || f.kind == fkFloatArr {
			if !set {
				continue
			}
			n := int(r.uvar())
			if f.kind == fkFloatArr {
				obj[f.name] = d.floatCol(r, f, n)
			} else {
				obj[f.name] = d.rows(r, d.schemas[f.child], n)
			}
			continue
		}
		if set {
			d.readScalar(r, f, &st[i])
		}
		obj[f.name] = d.slotValue(f, st[i])
	}
	return obj
}

func (d *Decoder) readScalar(r *reader, f *dfield, s *slot) {
	switch f.kind {
	case fkBool:
		s.a, s.set, s.null = int64(r.u8()&1), true, false
	case fkInt:
		s.a, s.set, s.null = s.a+r.zig(), true, false
	case fkString:
		v := r.uvar()
		if v == 0 {
			d.strs = append(d.strs, r.str())
			s.a = int64(len(d.strs) - 1)
		} else {
			s.a = int64(v - 1)
		}
		s.set, s.null = true, false
	case fkFloat, fkNullFloat:
		base := s.a
		if f.kind == fkNullFloat {
			if r.u8() == 0 {
				*s = slot{set: true, null: true}
				return
			}
			if s.null {
				base = 0
			}
		}
		switch f.enc {
		case EncQ:
			s.a = base + r.zig()
		case EncF64:
			s.a = int64(math.Float64bits(r.f64()))
		default:
			b := r.take(4)
			if b != nil {
				s.a = int64(binary.LittleEndian.Uint32(b))
			}
		}
		s.set, s.null = true, false
	}
}

func (d *Decoder) slotValue(f *dfield, s slot) any {
	if s.null {
		return nil
	}
	switch f.kind {
	case fkBool:
		return s.a == 1
	case fkInt:
		return float64(s.a)
	case fkString:
		if int(s.a) < len(d.strs) {
			return d.strs[s.a]
		}
		return ""
	}
	switch f.enc {
	case EncQ:
		return float64(s.a) / f.scale
	case EncF64:
		return math.Float64frombits(uint64(s.a))
	default:
		return float64(math.Float32frombits(uint32(s.a)))
	}
}

func (d *Decoder) readBatch(r *reader) Batch {
	id := uint32(r.uvar())
	sch := d.schemas[id]
	if sch == nil {
		r.fail(fmt.Errorf("wire: unknown schema %d", id))
		return Batch{}
	}
	b := Batch{Part: int(r.uvar()), Parts: int(r.uvar())}
	n := int(r.uvar())
	if r.err == nil {
		b.Rows = d.rows(r, sch, n)
	}
	return b
}

func (d *Decoder) rows(r *reader, sch *dschema, n int) []map[string]any {
	if sch == nil || n < 0 || n > maxRows {
		r.fail(errors.New("wire: bad row set"))
		return nil
	}
	rows := make([]map[string]any, n)
	for i := range rows {
		rows[i] = make(map[string]any, len(sch.fields))
	}
	for i := range sch.fields {
		f := &sch.fields[i]
		if r.err != nil {
			return nil
		}
		switch f.kind {
		case fkBool:
			for j, v := range d.boolCol(r, n) {
				rows[j][f.name] = v
			}
		case fkInt:
			for j, v := range d.floatCol(r, f, n) {
				rows[j][f.name] = v
			}
		case fkFloat:
			for j, v := range d.floatCol(r, f, n) {
				rows[j][f.name] = v
			}
		case fkNullFloat:
			pres := d.boolCol(r, n)
			cnt := 0
			for _, p := range pres {
				if p {
					cnt++
				}
			}
			var vals []float64
			if cnt > 0 {
				vals = d.floatCol(r, f, cnt)
			}
			k := 0
			for j, p := range pres {
				if p && k < len(vals) {
					rows[j][f.name] = vals[k]
					k++
				} else {
					rows[j][f.name] = nil
				}
			}
		case fkString:
			for j, v := range d.strCol(r, n) {
				rows[j][f.name] = v
			}
		}
	}
	if r.err != nil {
		return nil
	}
	return rows
}

func (d *Decoder) boolCol(r *reader, n int) []bool {
	out := make([]bool, n)
	switch mode := r.u8(); mode {
	case colConst:
		v := r.u8() == 1
		for i := range out {
			out[i] = v
		}
	case colBits:
		b := r.take((n + 7) / 8)
		if b != nil {
			for i := range out {
				out[i] = b[i>>3]>>(uint(i)&7)&1 == 1
			}
		}
	default:
		r.fail(fmt.Errorf("wire: bad bool column mode %d", mode))
	}
	return out
}

func (d *Decoder) strCol(r *reader, n int) []string {
	out := make([]string, n)
	switch mode := r.u8(); mode {
	case colConst:
		s := d.readStr(r)
		for i := range out {
			out[i] = s
		}
	case colDict:
		for i := range out {
			out[i] = d.readStr(r)
		}
	default:
		r.fail(fmt.Errorf("wire: bad string column mode %d", mode))
	}
	return out
}

func (d *Decoder) floatCol(r *reader, f *dfield, n int) []float64 {
	if n < 0 || n > maxRows {
		r.fail(errors.New("wire: bad column length"))
		return nil
	}
	out := make([]float64, n)
	scale := 1.0
	isQ := f.kind == fkInt || f.enc == EncQ
	if f.kind != fkInt && f.enc == EncQ {
		scale = f.scale
	}
	mode := r.u8()
	switch mode {
	case colConst:
		var v float64
		switch {
		case isQ:
			v = float64(r.zig()) / scale
		case f.enc == EncF64:
			v = r.f64()
		default:
			v = r.f32()
		}
		for i := range out {
			out[i] = v
		}
	case colLinInt:
		q0, st := r.zig(), r.zig()
		for i := range out {
			out[i] = float64(q0+int64(i)*st) / scale
		}
	case colLinF:
		q0 := r.zig()
		step := r.f64()
		for i := range out {
			p := float64(i) * step
			out[i] = float64(int64(math.Floor(float64(q0)+float64(p)+0.5))) / scale
		}
	case colDelta:
		var q int64
		for i := range out {
			if i == 0 {
				q = r.zig()
			} else {
				q += r.zig()
			}
			out[i] = float64(q) / scale
		}
	case colRaw32:
		r.align(4)
		b := r.take(4 * n)
		for i := 0; b != nil && i < n; i++ {
			out[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:])))
		}
	case colRaw64:
		r.align(8)
		b := r.take(8 * n)
		for i := 0; b != nil && i < n; i++ {
			out[i] = math.Float64frombits(binary.LittleEndian.Uint64(b[8*i:]))
		}
	case colAxisRef:
		idx := int(r.uvar())
		if idx >= len(d.axes) || len(d.axes[idx]) != n {
			r.fail(errors.New("wire: bad axis reference"))
			return out
		}
		copy(out, d.axes[idx])
		return out
	default:
		r.fail(fmt.Errorf("wire: bad float column mode %d", mode))
		return out
	}
	if f.kind != fkInt && r.err == nil && mode != colConst &&
		n >= AxisMinRows && n <= axisMaxRows && len(d.axes) < MaxAxes {
		d.axes = append(d.axes, append([]float64(nil), out...))
	}
	return out
}
