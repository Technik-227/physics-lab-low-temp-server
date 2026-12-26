package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
)

const (
	verNibble = 0x20

	kindSchema = 1
	kindFrame  = 2
	kindBatch  = 3
	kindEnv    = 4
)

const (
	colConst   = 0
	colLinInt  = 1
	colLinF    = 2
	colDelta   = 3
	colRaw32   = 4
	colAxisRef = 5
	colBits    = 6
	colDict    = 7
	colRaw64   = 8
)

const (
	AxisMinRows = 8
	MaxAxes     = 64
	axisMaxRows = 1 << 16
)

var ErrUnsupported = errors.New("wire: unsupported value")

type Stats struct {
	Schemas, Frames, Batches, Envelopes int64
	Sanitized                           int64
}

type slot struct {
	a         int64
	set, null bool
}

type slotState struct{ cur, prev []slot }

type axisEntry struct {
	enc NumEnc
	dec uint8
	key []uint64
}

type Encoder struct {
	c     *Codec
	ids   map[*schema]uint32
	state map[*schema]*slotState
	strs  map[string]uint32
	axes  []axisEntry
	axIdx map[uint64][]int
	scr   struct {
		f  []float64
		q  []int64
		u  []uint64
		b  []bool
		s  []string
		rv []reflect.Value
	}
	Stats Stats
}

func (c *Codec) NewEncoder() *Encoder {
	return &Encoder{
		c:     c,
		ids:   map[*schema]uint32{},
		state: map[*schema]*slotState{},
		strs:  map[string]uint32{},
		axIdx: map[uint64][]int{},
	}
}

func (e *Encoder) IsIdleFrame(v any) bool {
	rv := indirect(reflect.ValueOf(v))
	if !rv.IsValid() || rv.Kind() != reflect.Struct {
		return false
	}
	sch, err := e.c.schemaFor(rv.Type())
	if err != nil || sch.phaseIdx < 0 {
		return false
	}
	return rv.FieldByIndex(sch.fields[sch.phaseIdx].index).String() == "IDLE"
}

func (e *Encoder) Append(dst []byte, v any) ([]byte, error) {
	rv := indirect(reflect.ValueOf(v))
	if !rv.IsValid() || rv.Kind() != reflect.Struct {
		return dst, fmt.Errorf("%w: %T is not a struct", ErrUnsupported, v)
	}
	sch, err := e.c.schemaFor(rv.Type())
	if err != nil {
		return dst, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if sch.env != nil {
		return e.appendEnv(dst, rv, sch)
	}
	if !sch.supportsBinary() {
		return dst, fmt.Errorf("%w: %s has interface fields", ErrUnsupported, sch.name)
	}
	dst = e.define(dst, sch)
	dst = e.appendFrame(dst, rv, sch)
	e.Stats.Frames++
	return dst, nil
}

func (e *Encoder) appendEnv(dst []byte, rv reflect.Value, sch *schema) ([]byte, error) {
	pv := indirect(rv.FieldByIndex(sch.env.payloadIdx))
	if !pv.IsValid() || pv.Kind() != reflect.Struct {
		return dst, fmt.Errorf("%w: envelope payload must be a struct", ErrUnsupported)
	}
	psch, err := e.c.schemaFor(pv.Type())
	if err != nil {
		return dst, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if psch.env != nil || !psch.supportsBinary() {
		return dst, fmt.Errorf("%w: payload %s not encodable", ErrUnsupported, psch.name)
	}
	dst = e.define(dst, psch)
	dst = append(dst, verNibble|kindEnv)
	dst = e.putStr(dst, rv.FieldByIndex(sch.env.typeIdx).String())
	dst = e.putStr(dst, sch.env.payloadKey)
	dst = e.appendFrame(dst, pv, psch)
	e.Stats.Envelopes++
	return dst, nil
}

func (e *Encoder) AppendBatch(dst []byte, rows []any, part, parts int) ([]byte, error) {
	if len(rows) == 0 {
		return dst, nil
	}
	rvs := e.scr.rv[:0]
	var sch *schema
	for _, r := range rows {
		v := indirect(reflect.ValueOf(r))
		if !v.IsValid() || v.Kind() != reflect.Struct {
			return dst, fmt.Errorf("%w: batch row %T is not a struct", ErrUnsupported, r)
		}
		s, err := e.c.schemaFor(v.Type())
		if err != nil {
			return dst, fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
		if sch == nil {
			sch = s
		} else if s != sch {
			return dst, fmt.Errorf("%w: mixed batch types", ErrUnsupported)
		}
		rvs = append(rvs, v)
	}
	e.scr.rv = rvs
	defer func() { clear(e.scr.rv); e.scr.rv = e.scr.rv[:0] }()
	if sch.env != nil || sch.hasArrays || !sch.supportsBinary() {
		return dst, fmt.Errorf("%w: %s cannot be batched", ErrUnsupported, sch.name)
	}
	dst = e.define(dst, sch)
	dst = append(dst, verNibble|kindBatch)
	dst = binary.AppendUvarint(dst, uint64(e.ids[sch]))
	dst = binary.AppendUvarint(dst, uint64(part))
	dst = binary.AppendUvarint(dst, uint64(parts))
	dst = binary.AppendUvarint(dst, uint64(len(rvs)))
	dst = e.putColumns(dst, sch, rvs)
	e.Stats.Batches++
	return dst, nil
}

func (e *Encoder) Batchable(v any) bool {
	rv := indirect(reflect.ValueOf(v))
	if !rv.IsValid() || rv.Kind() != reflect.Struct {
		return false
	}
	sch, err := e.c.schemaFor(rv.Type())
	return err == nil && sch.env == nil && !sch.hasArrays && sch.supportsBinary()
}

func (e *Encoder) define(dst []byte, sch *schema) []byte {
	if _, ok := e.ids[sch]; ok {
		return dst
	}
	for i := range sch.fields {
		if sch.fields[i].kind == fkStructArr {
			dst = e.define(dst, sch.fields[i].child)
		}
	}
	id := uint32(len(e.ids))
	e.ids[sch] = id
	dst = append(dst, verNibble|kindSchema)
	dst = binary.AppendUvarint(dst, uint64(id))
	dst = appendStr(dst, sch.name)
	dst = binary.AppendUvarint(dst, uint64(len(sch.fields)))
	for i := range sch.fields {
		f := &sch.fields[i]
		dst = appendStr(dst, f.name)
		dst = append(dst, byte(f.kind), byte(f.pol.Enc), f.pol.Decimals)
		if f.kind == fkStructArr {
			dst = binary.AppendUvarint(dst, uint64(e.ids[f.child]))
		}
	}
	e.Stats.Schemas++
	return dst
}

func appendStr(dst []byte, s string) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(s)))
	return append(dst, s...)
}

func appendZigzag(dst []byte, v int64) []byte {
	return binary.AppendUvarint(dst, uint64(v<<1)^uint64(v>>63))
}

func (e *Encoder) putStr(dst []byte, s string) []byte {
	if idx, ok := e.strs[s]; ok {
		return binary.AppendUvarint(dst, uint64(idx)+1)
	}
	e.strs[s] = uint32(len(e.strs))
	dst = append(dst, 0)
	return appendStr(dst, s)
}

func (e *Encoder) stateFor(sch *schema) *slotState {
	st := e.state[sch]
	if st == nil {
		st = &slotState{cur: make([]slot, len(sch.fields)), prev: make([]slot, len(sch.fields))}
		e.state[sch] = st
	}
	return st
}

func (e *Encoder) appendFrame(dst []byte, rv reflect.Value, sch *schema) []byte {
	st := e.stateFor(sch)
	dst = append(dst, verNibble|kindFrame)
	dst = binary.AppendUvarint(dst, uint64(e.ids[sch]))
	bm := len(dst)
	for i := 0; i < sch.bitmapLen; i++ {
		dst = append(dst, 0)
	}
	for i := range sch.fields {
		f := &sch.fields[i]
		fv := rv.FieldByIndex(f.index)
		if f.kind == fkStructArr || f.kind == fkFloatArr {
			if fv.Len() == 0 {
				continue
			}
			dst[bm+i>>3] |= 1 << (uint(i) & 7)
			dst = e.putArray(dst, f, fv)
			continue
		}
		var changed bool
		dst, st.cur[i], changed = e.scalar(dst, f, fv, st.prev[i])
		if changed {
			dst[bm+i>>3] |= 1 << (uint(i) & 7)
		}
	}
	st.cur, st.prev = st.prev, st.cur
	return dst
}

func (e *Encoder) scalar(dst []byte, f *field, fv reflect.Value, prev slot) ([]byte, slot, bool) {
	switch f.kind {
	case fkBool:
		cur := slot{set: true}
		if fv.Bool() {
			cur.a = 1
		}
		if prev == cur {
			return dst, cur, false
		}
		return append(dst, byte(cur.a)), cur, true

	case fkInt:
		cur := slot{set: true}
		switch fv.Kind() {
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			cur.a = int64(fv.Uint())
		default:
			cur.a = fv.Int()
		}
		if prev == cur {
			return dst, cur, false
		}
		return appendZigzag(dst, cur.a-prev.a), cur, true

	case fkString:
		s := fv.String()
		if idx, ok := e.strs[s]; ok {
			cur := slot{a: int64(idx), set: true}
			if prev == cur {
				return dst, cur, false
			}
			return binary.AppendUvarint(dst, uint64(idx)+1), cur, true
		}
		dst = e.putStr(dst, s)
		return dst, slot{a: int64(e.strs[s]), set: true}, true

	case fkFloat:
		cur := e.floatSlot(f, fv.Float())
		if prev == cur {
			return dst, cur, false
		}
		return e.putFloatVal(dst, f, cur, prev.a), cur, true

	case fkNullFloat:
		if fv.IsNil() {
			cur := slot{set: true, null: true}
			if prev == cur {
				return dst, cur, false
			}
			return append(dst, 0), cur, true
		}
		cur := e.floatSlot(f, fv.Elem().Float())
		if prev == cur {
			return dst, cur, false
		}
		dst = append(dst, 1)
		base := prev.a
		if prev.null {
			base = 0
		}
		return e.putFloatVal(dst, f, cur, base), cur, true
	}
	return dst, slot{}, false
}

func (e *Encoder) floatSlot(f *field, x float64) slot {
	switch f.pol.Enc {
	case EncQ:
		q, ok := quant(x, f.scale)
		if !ok {
			e.Stats.Sanitized++
			q = 0
		}
		return slot{a: q, set: true}
	case EncF64:
		return slot{a: int64(math.Float64bits(x)), set: true}
	default:
		return slot{a: int64(math.Float32bits(float32(x))), set: true}
	}
}

func (e *Encoder) putFloatVal(dst []byte, f *field, cur slot, prevA int64) []byte {
	switch f.pol.Enc {
	case EncQ:
		return appendZigzag(dst, cur.a-prevA)
	case EncF64:
		return binary.LittleEndian.AppendUint64(dst, uint64(cur.a))
	default:
		return binary.LittleEndian.AppendUint32(dst, uint32(cur.a))
	}
}

func (e *Encoder) putArray(dst []byte, f *field, fv reflect.Value) []byte {
	n := fv.Len()
	dst = binary.AppendUvarint(dst, uint64(n))
	if f.kind == fkFloatArr {
		vals := e.scr.f[:0]
		for i := 0; i < n; i++ {
			vals = append(vals, indirect(fv.Index(i)).Float())
		}
		e.scr.f = vals
		return e.putFloatCol(dst, f.pol, f.scale, vals)
	}
	rows := make([]reflect.Value, 0, n)
	for i := 0; i < n; i++ {
		rows = append(rows, indirect(fv.Index(i)))
	}
	return e.putColumns(dst, f.child, rows)
}

func (e *Encoder) putColumns(dst []byte, sch *schema, rows []reflect.Value) []byte {
	for i := range sch.fields {
		f := &sch.fields[i]
		switch f.kind {
		case fkBool:
			b := e.scr.b[:0]
			for _, r := range rows {
				b = append(b, r.FieldByIndex(f.index).Bool())
			}
			e.scr.b = b
			dst = putBoolCol(dst, b)
		case fkInt:
			q := e.scr.q[:0]
			for _, r := range rows {
				v := r.FieldByIndex(f.index)
				switch v.Kind() {
				case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
					q = append(q, int64(v.Uint()))
				default:
					q = append(q, v.Int())
				}
			}
			e.scr.q = q
			dst = e.putQCol(dst, q, false, false, EncQ, 0)
		case fkFloat:
			vals := e.scr.f[:0]
			for _, r := range rows {
				vals = append(vals, r.FieldByIndex(f.index).Float())
			}
			e.scr.f = vals
			dst = e.putFloatCol(dst, f.pol, f.scale, vals)
		case fkNullFloat:
			pres := e.scr.b[:0]
			vals := e.scr.f[:0]
			for _, r := range rows {
				v := r.FieldByIndex(f.index)
				if v.IsNil() {
					pres = append(pres, false)
				} else {
					pres = append(pres, true)
					vals = append(vals, v.Elem().Float())
				}
			}
			e.scr.b, e.scr.f = pres, vals
			dst = putBoolCol(dst, pres)
			if len(vals) > 0 {
				dst = e.putFloatCol(dst, f.pol, f.scale, vals)
			}
		case fkString:
			ss := e.scr.s[:0]
			for _, r := range rows {
				ss = append(ss, r.FieldByIndex(f.index).String())
			}
			e.scr.s = ss
			dst = e.putStrCol(dst, ss)
		}
	}
	return dst
}

func putBoolCol(dst []byte, b []bool) []byte {
	same := true
	for _, v := range b[1:] {
		if v != b[0] {
			same = false
			break
		}
	}
	if same {
		dst = append(dst, colConst)
		if b[0] {
			return append(dst, 1)
		}
		return append(dst, 0)
	}
	dst = append(dst, colBits)
	var cur byte
	for i, v := range b {
		if v {
			cur |= 1 << (uint(i) & 7)
		}
		if i&7 == 7 {
			dst = append(dst, cur)
			cur = 0
		}
	}
	if len(b)&7 != 0 {
		dst = append(dst, cur)
	}
	return dst
}

func (e *Encoder) putStrCol(dst []byte, ss []string) []byte {
	same := true
	for _, s := range ss[1:] {
		if s != ss[0] {
			same = false
			break
		}
	}
	if same {
		dst = append(dst, colConst)
		return e.putStr(dst, ss[0])
	}
	dst = append(dst, colDict)
	for _, s := range ss {
		dst = e.putStr(dst, s)
	}
	return dst
}

func padTo(dst []byte, align int) []byte {
	for len(dst)%align != 0 {
		dst = append(dst, 0)
	}
	return dst
}

func (e *Encoder) putFloatCol(dst []byte, pol FieldPolicy, scale float64, v []float64) []byte {
	switch pol.Enc {
	case EncQ:
		qs := e.scr.q[:0]
		for _, x := range v {
			q, ok := quant(x, scale)
			if !ok {
				e.scr.q = qs
				return e.putRaw64(dst, v)
			}
			qs = append(qs, q)
		}
		e.scr.q = qs
		return e.putQCol(dst, qs, true, true, EncQ, pol.Decimals)
	case EncF64:
		return e.putRaw64(dst, v)
	default:
		return e.putRaw32(dst, v)
	}
}

func allEqualI(q []int64) bool {
	for _, x := range q[1:] {
		if x != q[0] {
			return false
		}
	}
	return true
}

func (e *Encoder) putQCol(dst []byte, qs []int64, allowLinF, axis bool, enc NumEnc, dec uint8) []byte {
	n := len(qs)
	if allEqualI(qs) {
		dst = append(dst, colConst)
		return appendZigzag(dst, qs[0])
	}
	var keys []uint64
	if axis && n >= AxisMinRows && n <= axisMaxRows {
		keys = e.scr.u[:0]
		for _, q := range qs {
			keys = append(keys, uint64(q))
		}
		e.scr.u = keys
		if idx, ok := e.axisFind(enc, dec, keys); ok {
			dst = append(dst, colAxisRef)
			return binary.AppendUvarint(dst, uint64(idx))
		}
	}
	mode := colDelta
	var stepF float64
	if n >= 4 {
		stepF = float64(qs[n-1]-qs[0]) / float64(n-1)
		if stepF == math.Trunc(stepF) && math.Abs(stepF) < (1<<31) {
			st := int64(stepF)
			ok := true
			for i, q := range qs {
				if q != qs[0]+int64(i)*st {
					ok = false
					break
				}
			}
			if ok {
				dst = append(dst, colLinInt)
				dst = appendZigzag(dst, qs[0])
				dst = appendZigzag(dst, st)
				mode = colLinInt
			}
		} else if allowLinF {
			ok := true
			for i, q := range qs {
				p := float64(i) * stepF
				if int64(math.Floor(float64(qs[0])+float64(p)+0.5)) != q {
					ok = false
					break
				}
			}
			if ok {
				dst = append(dst, colLinF)
				dst = appendZigzag(dst, qs[0])
				dst = binary.LittleEndian.AppendUint64(dst, math.Float64bits(stepF))
				mode = colLinF
			}
		}
	}
	if mode == colDelta {
		dst = append(dst, colDelta)
		dst = appendZigzag(dst, qs[0])
		for i := 1; i < n; i++ {
			dst = appendZigzag(dst, qs[i]-qs[i-1])
		}
	}
	if keys != nil {
		e.axisAdd(enc, dec, keys)
	}
	return dst
}

func (e *Encoder) putRaw32(dst []byte, v []float64) []byte {
	n := len(v)
	same := true
	b0 := math.Float32bits(float32(v[0]))
	for _, x := range v[1:] {
		if math.Float32bits(float32(x)) != b0 {
			same = false
			break
		}
	}
	if same {
		dst = append(dst, colConst)
		return binary.LittleEndian.AppendUint32(dst, b0)
	}
	var keys []uint64
	if n >= AxisMinRows && n <= axisMaxRows {
		keys = e.scr.u[:0]
		for _, x := range v {
			keys = append(keys, uint64(math.Float32bits(float32(x))))
		}
		e.scr.u = keys
		if idx, ok := e.axisFind(EncF32, 0, keys); ok {
			dst = append(dst, colAxisRef)
			return binary.AppendUvarint(dst, uint64(idx))
		}
	}
	dst = append(dst, colRaw32)
	dst = padTo(dst, 4)
	for _, x := range v {
		dst = binary.LittleEndian.AppendUint32(dst, math.Float32bits(float32(x)))
	}
	if keys != nil {
		e.axisAdd(EncF32, 0, keys)
	}
	return dst
}

func (e *Encoder) putRaw64(dst []byte, v []float64) []byte {
	n := len(v)
	var keys []uint64
	if n >= AxisMinRows && n <= axisMaxRows {
		keys = e.scr.u[:0]
		for _, x := range v {
			keys = append(keys, math.Float64bits(x))
		}
		e.scr.u = keys
		if idx, ok := e.axisFind(EncF64, 0, keys); ok {
			dst = append(dst, colAxisRef)
			return binary.AppendUvarint(dst, uint64(idx))
		}
	}
	dst = append(dst, colRaw64)
	dst = padTo(dst, 8)
	for _, x := range v {
		dst = binary.LittleEndian.AppendUint64(dst, math.Float64bits(x))
	}
	if keys != nil {
		e.axisAdd(EncF64, 0, keys)
	}
	return dst
}

func hashKey(enc NumEnc, dec uint8, key []uint64) uint64 {
	h := uint64(14695981039346656037)
	h = (h ^ uint64(enc)) * 1099511628211
	h = (h ^ uint64(dec)) * 1099511628211
	for _, k := range key {
		h = (h ^ k) * 1099511628211
	}
	return h
}

func (e *Encoder) axisFind(enc NumEnc, dec uint8, key []uint64) (int, bool) {
	for _, i := range e.axIdx[hashKey(enc, dec, key)] {
		a := &e.axes[i]
		if a.enc != enc || a.dec != dec || len(a.key) != len(key) {
			continue
		}
		eq := true
		for j := range key {
			if a.key[j] != key[j] {
				eq = false
				break
			}
		}
		if eq {
			return i, true
		}
	}
	return 0, false
}

func (e *Encoder) axisAdd(enc NumEnc, dec uint8, key []uint64) {
	if len(e.axes) >= MaxAxes {
		return
	}
	h := hashKey(enc, dec, key)
	e.axes = append(e.axes, axisEntry{enc: enc, dec: dec, key: append([]uint64(nil), key...)})
	e.axIdx[h] = append(e.axIdx[h], len(e.axes)-1)
}
