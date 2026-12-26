package wire

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"unicode/utf8"
)

func (c *Codec) AppendJSON(dst []byte, v any) ([]byte, error) {
	rv := indirect(reflect.ValueOf(v))
	if !rv.IsValid() || rv.Kind() != reflect.Struct {
		return appendStdJSON(dst, v)
	}
	sch, err := c.schemaFor(rv.Type())
	if err != nil {
		return appendStdJSON(dst, v)
	}
	return c.appendObject(dst, rv, sch), nil
}

func AppendStdJSON(dst []byte, v any) ([]byte, error) { return appendStdJSON(dst, v) }

func appendStdJSON(dst []byte, v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return dst, err
	}
	return append(dst, b...), nil
}

func (c *Codec) appendObject(dst []byte, rv reflect.Value, sch *schema) []byte {
	dst = append(dst, '{')
	first := true
	for i := range sch.fields {
		f := &sch.fields[i]
		fv := rv.FieldByIndex(f.index)
		if f.omitEmpty && isEmptyValue(fv) {
			continue
		}
		if !first {
			dst = append(dst, ',')
		}
		first = false
		dst = appendJSONString(dst, f.name)
		dst = append(dst, ':')
		dst = c.appendJSONValue(dst, f, fv)
	}
	return append(dst, '}')
}

func isEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.String, reflect.Slice, reflect.Map, reflect.Array:
		return v.Len() == 0
	case reflect.Ptr, reflect.Interface:
		return v.IsNil()
	}
	return false
}

func (c *Codec) appendJSONValue(dst []byte, f *field, fv reflect.Value) []byte {
	switch f.kind {
	case fkBool:
		return strconv.AppendBool(dst, fv.Bool())
	case fkInt:
		switch fv.Kind() {
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return strconv.AppendUint(dst, fv.Uint(), 10)
		}
		return strconv.AppendInt(dst, fv.Int(), 10)
	case fkFloat:
		return c.appendJSONFloat(dst, f, fv.Float())
	case fkNullFloat:
		if fv.IsNil() {
			return append(dst, "null"...)
		}
		return c.appendJSONFloat(dst, f, fv.Elem().Float())
	case fkString:
		return appendJSONString(dst, fv.String())
	case fkFloatArr:
		if fv.IsNil() {
			return append(dst, "null"...)
		}
		dst = append(dst, '[')
		for i := 0; i < fv.Len(); i++ {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = c.appendJSONFloat(dst, f, indirect(fv.Index(i)).Float())
		}
		return append(dst, ']')
	case fkStructArr:
		if fv.IsNil() {
			return append(dst, "null"...)
		}
		dst = append(dst, '[')
		for i := 0; i < fv.Len(); i++ {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = c.appendObject(dst, indirect(fv.Index(i)), f.child)
		}
		return append(dst, ']')
	case fkAny:
		if fv.IsNil() {
			return append(dst, "null"...)
		}
		out, err := c.AppendJSON(dst, fv.Interface())
		if err != nil {
			return append(dst, "null"...)
		}
		return out
	}
	return append(dst, "null"...)
}

func (c *Codec) appendJSONFloat(dst []byte, f *field, x float64) []byte {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return append(dst, "null"...)
	}
	switch f.pol.Enc {
	case EncQ:
		if q, ok := quant(x, f.scale); ok {
			return strconv.AppendFloat(dst, float64(q)/f.scale, 'f', -1, 64)
		}
		return strconv.AppendFloat(dst, x, 'g', -1, 64)
	case EncF64:
		return strconv.AppendFloat(dst, x, 'g', -1, 64)
	}
	sig := c.policy.JSONSig
	if sig < 1 || sig > 17 {
		return strconv.AppendFloat(dst, x, 'g', -1, 64)
	}
	return strconv.AppendFloat(dst, x, 'g', sig, 64)
}

func appendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			switch {
			case b == '"' || b == '\\':
				dst = append(dst, '\\', b)
			case b == '\n':
				dst = append(dst, '\\', 'n')
			case b == '\r':
				dst = append(dst, '\\', 'r')
			case b == '\t':
				dst = append(dst, '\\', 't')
			case b < 0x20:
				dst = append(dst, '\\', 'u', '0', '0', hex[b>>4], hex[b&15])
			default:
				dst = append(dst, b)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			dst = append(dst, `\ufffd`...)
		} else {
			dst = append(dst, s[i:i+size]...)
		}
		i += size
	}
	return append(dst, '"')
}
