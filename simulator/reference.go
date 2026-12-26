package simulator

type ReferenceSeries struct {
	Name   string
	Values []float64
}

type ReferenceSet struct {
	Lab    string
	XName  string
	X      []float64
	Series []ReferenceSeries
}

func ReferenceLabs() []string { return []string{"field", "thermal", "schubnikov"} }

func Reference(lab string) (ReferenceSet, bool) {
	switch lab {
	case "field":
		t := fieldTable
		rs := ReferenceSet{Lab: lab, XName: "temperatureK", X: append([]float64(nil), t.temps...)}
		for c, ys := range t.curves {
			name := "rhoH0"
			if c > 0 {
				name = "rhoH15kOe_a" + trimFloat(fieldCurveAngles[c-1])
			}
			rs.Series = append(rs.Series, ReferenceSeries{Name: name, Values: append([]float64(nil), ys...)})
		}
		return rs, true
	case "thermal":
		d := pbBuildCurveData()
		return ReferenceSet{Lab: lab, XName: "temperatureK", X: d.TemperatureK, Series: []ReferenceSeries{
			{Name: "lambdaSC", Values: d.LambdaSC}, {Name: "lambdaN", Values: d.LambdaN},
		}}, true
	case "schubnikov":
		rs := ReferenceSet{Lab: lab, XName: "temperatureK", X: make([]float64, schSweepPoints)}
		for i := range rs.X {
			rs.X[i] = schGridTemp(i)
		}
		for c := 1; c <= schCurveCount; c++ {
			rs.Series = append(rs.Series, ReferenceSeries{
				Name:   "rho" + trimFloat(float64(c)),
				Values: append([]float64(nil), schRhoDatasetTable[c][:]...),
			})
		}
		return rs, true
	}
	return ReferenceSet{}, false
}

func trimFloat(v float64) string {
	if v == float64(int(v)) {
		return itoa(int(v))
	}
	return "x"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
