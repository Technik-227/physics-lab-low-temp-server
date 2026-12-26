package wire

import (
	"bufio"
	"errors"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode"
)

type Series struct {
	Name   string
	Values []float64
}

const SeriesHashMagic = "PL1"

var errBadSeries = errors.New("wire: malformed series-hash text")

func WriteSeriesHash(w io.Writer, cols []Series, sig int) error {
	bw := bufio.NewWriterSize(w, 8<<10)
	var tmp [32]byte
	bw.WriteString(SeriesHashMagic)
	for _, c := range cols {
		bw.WriteByte(';')
		bw.WriteString(c.Name)
		for _, v := range c.Values {
			bw.WriteByte('#')
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			if sig > 0 && sig <= 17 {
				bw.Write(strconv.AppendFloat(tmp[:0], v, 'g', sig, 64))
			} else {
				bw.Write(strconv.AppendFloat(tmp[:0], v, 'g', -1, 64))
			}
		}
	}
	return bw.Flush()
}

func AppendSeriesHash(dst []byte, cols []Series, sig int) []byte {
	dst = append(dst, SeriesHashMagic...)
	for _, c := range cols {
		dst = append(dst, ';')
		dst = append(dst, c.Name...)
		for _, v := range c.Values {
			dst = append(dst, '#')
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			if sig > 0 && sig <= 17 {
				dst = strconv.AppendFloat(dst, v, 'g', sig, 64)
			} else {
				dst = strconv.AppendFloat(dst, v, 'g', -1, 64)
			}
		}
	}
	return dst
}

func ParseSeriesHash(s string) ([]Series, error) {
	parts := strings.Split(s, ";")
	if len(parts) == 0 || parts[0] != SeriesHashMagic {
		return nil, errBadSeries
	}
	out := make([]Series, 0, len(parts)-1)
	for _, p := range parts[1:] {
		toks := strings.Split(p, "#")
		if toks[0] == "" {
			return nil, errBadSeries
		}
		ser := Series{Name: toks[0], Values: make([]float64, len(toks)-1)}
		for i, t := range toks[1:] {
			if t == "" {
				ser.Values[i] = math.NaN()
				continue
			}
			v, err := strconv.ParseFloat(t, 64)
			if err != nil {
				return nil, errBadSeries
			}
			ser.Values[i] = v
		}
		out = append(out, ser)
	}
	return out, nil
}

func ColumnStruct(cols []Series) (any, error) {
	fields := make([]reflect.StructField, len(cols))
	for i, c := range cols {
		if c.Name == "" || !unicode.IsLetter(rune(c.Name[0])) {
			return nil, errors.New("wire: bad column name " + strconv.Quote(c.Name))
		}
		goName := strings.ToUpper(c.Name[:1]) + c.Name[1:]
		for _, r := range goName {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
				return nil, errors.New("wire: bad column name " + strconv.Quote(c.Name))
			}
		}
		fields[i] = reflect.StructField{
			Name: goName,
			Type: reflect.TypeOf([]float64(nil)),
			Tag:  reflect.StructTag(`json:"` + c.Name + `"`),
		}
	}
	v := reflect.New(reflect.StructOf(fields)).Elem()
	for i, c := range cols {
		v.Field(i).Set(reflect.ValueOf(c.Values))
	}
	return v.Interface(), nil
}

func SliceSeries(cols []Series, lo, hi int) []Series {
	out := make([]Series, len(cols))
	for i, c := range cols {
		out[i] = Series{Name: c.Name, Values: c.Values[lo:hi]}
	}
	return out
}
