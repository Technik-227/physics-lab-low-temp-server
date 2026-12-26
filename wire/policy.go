package wire

import "math"

type NumEnc uint8

const (
	EncF32 NumEnc = 0
	EncQ   NumEnc = 1
	EncF64 NumEnc = 2
)

type FieldPolicy struct {
	Enc      NumEnc
	Decimals uint8
}

func F32() FieldPolicy             { return FieldPolicy{Enc: EncF32} }
func F64() FieldPolicy             { return FieldPolicy{Enc: EncF64} }
func Q(decimals uint8) FieldPolicy { return FieldPolicy{Enc: EncQ, Decimals: decimals} }

type Policy struct {
	byName  map[string]FieldPolicy
	Default FieldPolicy
	JSONSig int
}

func DefaultPolicy() *Policy {
	p := &Policy{byName: map[string]FieldPolicy{}, Default: F32(), JSONSig: 8}
	for name, d := range map[string]uint8{
		"temperatureK": 4, "targetTemperatureK": 4, "criticalTempK": 4,
		"criticalTempDerivativeK": 4, "upperSaddleTempK": 4,
		"timeS": 3, "timestamp": 3,
		"fieldOe": 3, "fieldH": 3, "angleDeg": 3,
		"pressureKbar": 3, "x": 4,
		"lowerProgress": 4, "cooldownProgress": 4,
		"solenoidCurrentA": 5,
	} {
		p.byName[name] = Q(d)
	}
	return p
}

func (p *Policy) Set(name string, fp FieldPolicy) { p.byName[name] = fp }

func (p *Policy) Lookup(name string) FieldPolicy {
	if fp, ok := p.byName[name]; ok {
		return fp
	}
	return p.Default
}

var pow10tab = [...]float64{1, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9, 1e10, 1e11, 1e12, 1e13, 1e14, 1e15}

func pow10(d uint8) float64 {
	if int(d) >= len(pow10tab) {
		d = uint8(len(pow10tab) - 1)
	}
	return pow10tab[d]
}

const maxQ = float64(1 << 52)

func quant(x, scale float64) (q int64, ok bool) {
	v := x * scale
	if math.IsNaN(v) || math.Abs(v) >= maxQ {
		return 0, false
	}
	return int64(math.Floor(v + 0.5)), true
}

func RoundSig(x float64, sig int) float64 {
	if x == 0 || math.IsNaN(x) || math.IsInf(x, 0) || sig < 1 {
		return x
	}
	if sig > 17 {
		return x
	}
	e := math.Floor(math.Log10(math.Abs(x)))
	p := float64(sig-1) - e
	if p > 300 || p < -300 {
		return x
	}
	if p >= 0 {
		s := math.Pow(10, p)
		return math.Round(x*s) / s
	}
	s := math.Pow(10, -p)
	return math.Round(x/s) * s
}
