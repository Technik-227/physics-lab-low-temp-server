package wire

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
)

type fkind uint8

const (
	fkBool      fkind = 1
	fkInt       fkind = 2
	fkFloat     fkind = 3
	fkNullFloat fkind = 4
	fkString    fkind = 5
	fkStructArr fkind = 6
	fkFloatArr  fkind = 7
	fkAny       fkind = 8
)

type field struct {
	name      string
	index     []int
	kind      fkind
	omitEmpty bool
	pol       FieldPolicy
	scale     float64
	child     *schema
}

type envelope struct {
	typeIdx    []int
	payloadIdx []int
	payloadKey string
	typeKey    string
}

type schema struct {
	typ       reflect.Type
	name      string
	fields    []field
	bitmapLen int
	phaseIdx  int
	env       *envelope
	hasArrays bool
}

type Codec struct {
	policy *Policy
	cache  sync.Map
}

type schemaEntry struct {
	s   *schema
	err error
}

func NewCodec(p *Policy) *Codec {
	if p == nil {
		p = DefaultPolicy()
	}
	return &Codec{policy: p}
}

var Default = NewCodec(nil)

func (c *Codec) Policy() *Policy { return c.policy }

func (c *Codec) schemaFor(t reflect.Type) (*schema, error) {
	if v, ok := c.cache.Load(t); ok {
		e := v.(*schemaEntry)
		return e.s, e.err
	}
	s, err := c.build(t, map[reflect.Type]bool{})
	v, _ := c.cache.LoadOrStore(t, &schemaEntry{s: s, err: err})
	e := v.(*schemaEntry)
	return e.s, e.err
}

func jsonName(sf reflect.StructField) (name string, omit, skip bool) {
	tag, has := sf.Tag.Lookup("json")
	if !has {
		return sf.Name, false, false
	}
	if tag == "-" {
		return "", false, true
	}
	parts := strings.Split(tag, ",")
	name = parts[0]
	if name == "" {
		name = sf.Name
	}
	for _, o := range parts[1:] {
		if o == "omitempty" {
			omit = true
		}
	}
	return name, omit, false
}

func (c *Codec) build(t reflect.Type, seen map[reflect.Type]bool) (*schema, error) {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("wire: %s is not a struct", t)
	}
	if seen[t] {
		return nil, fmt.Errorf("wire: recursive type %s", t)
	}
	seen[t] = true
	defer delete(seen, t)

	s := &schema{typ: t, name: t.String(), phaseIdx: -1}
	if err := c.collect(t, nil, s, seen); err != nil {
		return nil, err
	}
	s.bitmapLen = (len(s.fields) + 7) / 8
	for i, f := range s.fields {
		if f.kind == fkString && f.name == "phase" {
			s.phaseIdx = i
		}
		if f.kind == fkStructArr || f.kind == fkFloatArr {
			s.hasArrays = true
		}
	}
	if len(s.fields) == 2 && s.fields[0].kind == fkString && s.fields[1].kind == fkAny {
		s.env = &envelope{
			typeIdx: s.fields[0].index, typeKey: s.fields[0].name,
			payloadIdx: s.fields[1].index, payloadKey: s.fields[1].name,
		}
	}
	return s, nil
}

func (c *Codec) collect(t reflect.Type, prefix []int, s *schema, seen map[reflect.Type]bool) error {
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		idx := append(append([]int(nil), prefix...), i)
		if sf.Anonymous {
			if _, has := sf.Tag.Lookup("json"); !has {
				ft := sf.Type
				if ft.Kind() == reflect.Struct {
					if err := c.collect(ft, idx, s, seen); err != nil {
						return err
					}
					continue
				}
			}
		}
		if !sf.IsExported() {
			continue
		}
		name, omit, skip := jsonName(sf)
		if skip {
			continue
		}
		f := field{name: name, index: idx, omitEmpty: omit}
		ft := sf.Type
		switch ft.Kind() {
		case reflect.Bool:
			f.kind = fkBool
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			f.kind = fkInt
		case reflect.Float32, reflect.Float64:
			f.kind = fkFloat
		case reflect.String:
			f.kind = fkString
		case reflect.Interface:
			f.kind = fkAny
		case reflect.Ptr:
			if ft.Elem().Kind() == reflect.Float64 || ft.Elem().Kind() == reflect.Float32 {
				f.kind = fkNullFloat
			} else {
				return fmt.Errorf("wire: %s.%s: unsupported pointer type %s", t, sf.Name, ft)
			}
		case reflect.Slice:
			et := ft.Elem()
			for et.Kind() == reflect.Ptr {
				et = et.Elem()
			}
			switch et.Kind() {
			case reflect.Float64, reflect.Float32:
				f.kind = fkFloatArr
			case reflect.Struct:
				child, err := c.build(et, seen)
				if err != nil {
					return err
				}
				if child.hasArrays {
					return fmt.Errorf("wire: %s.%s: nested arrays are not supported", t, sf.Name)
				}
				f.kind = fkStructArr
				f.child = child
			default:
				return fmt.Errorf("wire: %s.%s: unsupported slice of %s", t, sf.Name, et)
			}
		default:
			return fmt.Errorf("wire: %s.%s: unsupported kind %s", t, sf.Name, ft.Kind())
		}
		if f.kind == fkFloat || f.kind == fkNullFloat || f.kind == fkFloatArr {
			f.pol = c.policy.Lookup(name)
			if f.pol.Enc == EncQ {
				f.scale = pow10(f.pol.Decimals)
			}
		}
		s.fields = append(s.fields, f)
	}
	return nil
}

func (s *schema) supportsBinary() bool {
	if s.env != nil {
		return true
	}
	for i := range s.fields {
		if s.fields[i].kind == fkAny {
			return false
		}
	}
	return true
}

func indirect(v reflect.Value) reflect.Value {
	for v.IsValid() && (v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return reflect.Value{}
		}
		v = v.Elem()
	}
	return v
}
