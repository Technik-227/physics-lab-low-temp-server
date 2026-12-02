package simulator

import (
	"fmt"
	"math"
	"sort"
)

// The reference resistivity curves of YBa2Cu3O7-d are compiled into this file
// as Go literals (fieldRawRows, bottom of the file): no CSV file, no
// //go:embed and no runtime parsing, so the binary is fully self-contained and
// cannot fail to find its data. The rows are validated once, at process start;
// inconsistent data stops the server immediately.

// Column layout of every row in fieldRawRows after the temperature column:
//
//	curve 1        H = 0
//	curves 2..9    H = 15 kOe, alpha = 0, 5, 10, 20, 30, 45, 60, 90 deg
const fieldDatasetCurveCount = 9

// fieldCurveAngles are the alpha values (deg) of curves 2..9, in column order.
var fieldCurveAngles = []float64{0, 5, 10, 20, 30, 45, 60, 90}

// fieldTable is shared, read-only, by every WebSocket connection.
var fieldTable = mustNewFieldRhoTable(fieldRawRows[:])

type fieldRhoTable struct {
	temps  []float64   // K, strictly ascending
	curves [][]float64 // [curve][point], uOhm*cm
}

func mustNewFieldRhoTable(rows [][1 + fieldDatasetCurveCount]float64) *fieldRhoTable {
	t, err := newFieldRhoTable(rows)
	if err != nil {
		panic("field lab: invalid built-in dataset (fieldRawRows in field_dataset.go): " + err.Error())
	}
	return t
}

// newFieldRhoTable validates the rows ({T, curve 1, ..., curve 9}) and turns
// them into column-oriented curves. It copies the data, so the caller's rows
// are never aliased.
func newFieldRhoTable(rows [][1 + fieldDatasetCurveCount]float64) (*fieldRhoTable, error) {
	if len(rows) < 2 {
		return nil, fmt.Errorf("need at least 2 data rows, got %d", len(rows))
	}
	t := &fieldRhoTable{
		temps:  make([]float64, 0, len(rows)),
		curves: make([][]float64, fieldDatasetCurveCount),
	}
	for c := range t.curves {
		t.curves[c] = make([]float64, 0, len(rows))
	}
	for i, row := range rows {
		temp := row[0]
		if math.IsNaN(temp) || math.IsInf(temp, 0) {
			return nil, fmt.Errorf("row %d: bad T_K %v", i+1, temp)
		}
		if n := len(t.temps); n > 0 && temp <= t.temps[n-1] {
			return nil, fmt.Errorf("row %d: T_K must be strictly ascending", i+1)
		}
		t.temps = append(t.temps, temp)
		for c := 0; c < fieldDatasetCurveCount; c++ {
			v := row[c+1]
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				return nil, fmt.Errorf("row %d: curve %d: bad value %v", i+1, c+1, v)
			}
			t.curves[c] = append(t.curves[c], v)
		}
	}
	return t, nil
}

// FieldDatasetSummary is logged by main() at startup.
func FieldDatasetSummary() string {
	n := len(fieldTable.temps)
	return fmt.Sprintf("%d points x %d curves, T = %.1f..%.1f K",
		n, len(fieldTable.curves), fieldTable.temps[0], fieldTable.temps[n-1])
}

// gridBetween returns the tabulated temperatures (the 100-point dataset grid)
// that lie between from and to, both included, ordered from "from" to "to".
func (t *fieldRhoTable) gridBetween(from, to float64) []float64 {
	lo, hi := math.Min(from, to), math.Max(from, to)
	out := make([]float64, 0, len(t.temps))
	for _, T := range t.temps {
		if T >= lo-1e-9 && T <= hi+1e-9 {
			out = append(out, T)
		}
	}
	if to < from { // descending sweep
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out
}

// interp returns rho of one tabulated curve at tempK (linear interpolation).
// Below the table rho is the first tabulated value (0, superconducting);
// above it the last segment is extended linearly.
func (t *fieldRhoTable) interp(curve int, tempK float64) float64 {
	ys := t.curves[curve]
	n := len(t.temps)
	if tempK <= t.temps[0] {
		return ys[0]
	}
	if tempK >= t.temps[n-1] {
		slope := (ys[n-1] - ys[n-2]) / (t.temps[n-1] - t.temps[n-2])
		return math.Max(0, ys[n-1]+slope*(tempK-t.temps[n-1]))
	}
	i := sort.SearchFloat64s(t.temps, tempK) // first index with temps[i] >= tempK, i >= 1 here
	if t.temps[i] == tempK {
		return ys[i] // on a grid point: the tabulated value itself, not y0 + 1*(y1-y0)
	}
	f := (tempK - t.temps[i-1]) / (t.temps[i] - t.temps[i-1])
	return ys[i-1] + f*(ys[i]-ys[i-1])
}

// interpAngle interpolates between the tabulated alpha curves (H = 15 kOe).
func (t *fieldRhoTable) interpAngle(angleDeg, tempK float64) float64 {
	last := len(fieldCurveAngles) - 1
	a := fieldClamp(angleDeg, fieldCurveAngles[0], fieldCurveAngles[last])
	hi := sort.SearchFloat64s(fieldCurveAngles, a)
	if hi == 0 || fieldCurveAngles[hi] == a {
		return t.interp(hi+1, tempK)
	}
	lo := hi - 1
	f := (a - fieldCurveAngles[lo]) / (fieldCurveAngles[hi] - fieldCurveAngles[lo])
	y0 := t.interp(lo+1, tempK)
	y1 := t.interp(hi+1, tempK)
	return y0 + f*(y1-y0)
}

// rho is the sample resistivity (uOhm*cm) for the given conditions. It is
// exact at every tabulated condition: H = 0 returns curve 1, H = 15 kOe returns
// the curve of the requested alpha (curves 2..9, no blending with curve 1).
// In between, alpha is interpolated linearly between neighbouring curves and
// H linearly between the H = 0 curve and the 15 kOe curve.
//
// Note that alpha only has an effect for H > 0: at H = 0 every alpha gives
// curve 1. The simulator therefore never leaves a selected angle at H = 0
// (see FieldSimulator.applyConditions / fieldEffectiveField).
func (t *fieldRhoTable) rho(tempK, fieldOe, angleDeg float64) float64 {
	f := fieldClamp(fieldOe/fieldRefOe, 0, 1)
	if f == 0 {
		return t.interp(0, tempK)
	}
	if f == 1 { // tabulated field: the alpha curve itself, bit-exact
		return math.Max(0, t.interpAngle(angleDeg, tempK))
	}
	base := t.interp(0, tempK)
	return math.Max(0, base+f*(t.interpAngle(angleDeg, tempK)-base))
}

// transitionK is the temperature of the steepest rho(T) slope on the grid,
// the usual operational definition of the transition temperature.
func (t *fieldRhoTable) transitionK(fieldOe, angleDeg float64) float64 {
	bestSlope, bestT := -1.0, t.temps[0]
	prev := t.rho(t.temps[0], fieldOe, angleDeg)
	for i := 1; i < len(t.temps); i++ {
		cur := t.rho(t.temps[i], fieldOe, angleDeg)
		slope := (cur - prev) / (t.temps[i] - t.temps[i-1])
		if slope > bestSlope {
			bestSlope, bestT = slope, 0.5*(t.temps[i]+t.temps[i-1])
		}
		prev = cur
	}
	return bestT
}

// ── upper saddle point ─────────────────────────────────────────────────────
// Port of detectUpperSaddle() in src/curveAnalysis.js (the function the chart
// marker and the highlighted table row both use), applied to the dataset grid
// of one (H, alpha) condition. The server sends the result in every telemetry
// frame as information / cross-check; the UI detects the saddle itself from the
// points of a run, so a half-recorded curve never shows a premature marker.
//
//	s_max   steepest segment slope of the curve
//	s_n     normal-state slope: median segment slope of the upper half of the
//	        range above the steepest segment
//	saddle  first point above the steepest segment whose outgoing segment slope
//	        is <= s_n + fieldSaddleFraction * (s_max - s_n)
const (
	fieldSaddleFraction  = 0.1
	fieldSaddleMinRatio  = 4.0 // s_max must be at least this many times s_n
	fieldSaddleMinPoints = 8
	fieldSaddleMinAbove  = 4 // segments needed above the steepest one
)

type fieldSaddle struct {
	TempK float64
	Rho   float64
}

func fieldMedian(v []float64) float64 {
	c := append([]float64(nil), v...)
	sort.Float64s(c)
	m := len(c) >> 1
	if len(c)%2 == 1 {
		return c[m]
	}
	return 0.5 * (c[m-1] + c[m])
}

// upperSaddle returns the upper saddle point of the rho(T) curve for the given
// conditions on the dataset grid, or ok = false when the curve has none (e.g.
// no transition).
func (t *fieldRhoTable) upperSaddle(fieldOe, angleDeg float64) (fieldSaddle, bool) {
	n := len(t.temps)
	if n < fieldSaddleMinPoints {
		return fieldSaddle{}, false
	}
	ys := make([]float64, n)
	for i, T := range t.temps {
		ys[i] = t.rho(T, fieldOe, angleDeg)
	}
	seg := make([]float64, n-1)
	jMax := 0
	for j := 0; j < n-1; j++ {
		if dx := t.temps[j+1] - t.temps[j]; dx > 0 {
			seg[j] = (ys[j+1] - ys[j]) / dx
		}
		if seg[j] > seg[jMax] {
			jMax = j
		}
	}
	sMax := seg[jMax]
	if !(sMax > 0) || jMax < 1 { // no rise, or its low-T side is not recorded
		return fieldSaddle{}, false
	}
	above := seg[jMax+1:]
	if len(above) < fieldSaddleMinAbove {
		return fieldSaddle{}, false
	}
	sNormal := math.Max(0, fieldMedian(above[len(above)>>1:]))
	if sMax < fieldSaddleMinRatio*math.Max(sNormal, 1e-12) {
		return fieldSaddle{}, false
	}
	limit := sNormal + fieldSaddleFraction*(sMax-sNormal)
	for k := jMax + 1; k < n-2; k++ {
		if seg[k] <= limit {
			return fieldSaddle{TempK: t.temps[k], Rho: ys[k]}, true
		}
	}
	return fieldSaddle{}, false
}

func fieldClamp(v, lo, hi float64) float64 {
	return math.Min(hi, math.Max(lo, v))
}

// fieldRawRows is ybco_resistivity_curves.csv (100 rows, T = 87.0..136.8 K),
// one row per temperature point:
//
//	{ T [K], rho curve 1 (H = 0), rho curves 2..9 (H = 15 kOe, alpha = 0 ... 90 deg) }
//
// rho is in uOhm*cm. To change the data, replace the rows: each CSV line
// becomes one {...} line.
var fieldRawRows = [...][1 + fieldDatasetCurveCount]float64{
	{87.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0},
	{87.503, 1e-07, 1e-07, 1e-07, 1e-07, 1e-07, 1e-07, 1e-07, 1e-07, 1e-07},
	{88.0061, 3e-07, 3e-07, 3e-07, 3e-07, 3e-07, 3e-07, 3e-07, 3e-07, 0.0003043},
	{88.5091, 1e-06, 1e-06, 1e-06, 1e-06, 1e-06, 1e-06, 1e-06, 0.0003889, 0.0006922},
	{89.0121, 3e-06, 3e-06, 3e-06, 3e-06, 3e-06, 3e-06, 0.0004963, 0.0009405, 0.0015003},
	{89.5152, 9.2e-06, 9.2e-06, 9.2e-06, 9.2e-06, 9.2e-06, 0.0005682, 0.0013009, 0.002138, 0.00304},
	{90.0182, 2.84e-05, 2.84e-05, 2.84e-05, 2.84e-05, 0.0006331, 0.0016758, 0.0031369, 0.0044463, 0.005646},
	{90.5212, 8.75e-05, 8.75e-05, 8.75e-05, 8.75e-05, 0.0022114, 0.0044098, 0.0066834, 0.0082405, 0.0094649},
	{91.0242, 0.0002685, 0.0002685, 0.0002685, 0.0030614, 0.0065315, 0.0097159, 0.0121594, 0.0133999, 0.0142484},
	{91.5273, 0.0008143, 0.0008143, 0.004997, 0.0104721, 0.0146241, 0.0171624, 0.0187168, 0.0191765, 0.0194089},
	{92.0303, 0.0023932, 0.0112685, 0.01812, 0.0222819, 0.0238436, 0.0245721, 0.0249154, 0.024649, 0.0243512},
	{92.5333, 0.0313578, 0.0308105, 0.0306024, 0.0308147, 0.0304605, 0.0301315, 0.0298174, 0.0292562, 0.0287378},
	{93.0364, 0.0356055, 0.0353775, 0.0349731, 0.0346792, 0.034249, 0.0338608, 0.0335077, 0.0330569, 0.0326295},
	{93.5394, 0.0363177, 0.0363083, 0.0362517, 0.0361663, 0.036017, 0.0358516, 0.0356822, 0.0354712, 0.0352584},
	{94.0424, 0.0369932, 0.0369929, 0.0369881, 0.0369748, 0.0369435, 0.0369002, 0.0368489, 0.0367821, 0.0367096},
	{94.5455, 0.0376461, 0.0376461, 0.0376458, 0.0376442, 0.0376391, 0.0376303, 0.0376182, 0.0376013, 0.0375815},
	{95.0485, 0.0382779, 0.0382779, 0.0382779, 0.0382777, 0.0382769, 0.0382754, 0.0382728, 0.038269, 0.0382641},
	{95.5515, 0.0388895, 0.0388895, 0.0388895, 0.0388895, 0.0388894, 0.0388891, 0.0388886, 0.0388878, 0.0388867},
	{96.0545, 0.0394823, 0.0394823, 0.0394823, 0.0394823, 0.0394822, 0.0394822, 0.0394821, 0.0394819, 0.0394817},
	{96.5576, 0.0400571, 0.0400571, 0.0400571, 0.0400571, 0.0400571, 0.0400571, 0.0400571, 0.040057, 0.040057},
	{97.0606, 0.040615, 0.040615, 0.040615, 0.040615, 0.040615, 0.040615, 0.040615, 0.040615, 0.040615},
	{97.5636, 0.041157, 0.041157, 0.041157, 0.041157, 0.041157, 0.041157, 0.041157, 0.041157, 0.041157},
	{98.0667, 0.0416838, 0.0416838, 0.0416838, 0.0416838, 0.0416838, 0.0416838, 0.0416838, 0.0416838, 0.0416838},
	{98.5697, 0.0421965, 0.0421965, 0.0421965, 0.0421965, 0.0421965, 0.0421965, 0.0421965, 0.0421965, 0.0421965},
	{99.0727, 0.0426957, 0.0426957, 0.0426957, 0.0426957, 0.0426957, 0.0426957, 0.0426957, 0.0426957, 0.0426957},
	{99.5758, 0.0431822, 0.0431822, 0.0431822, 0.0431822, 0.0431822, 0.0431822, 0.0431822, 0.0431822, 0.0431822},
	{100.0788, 0.0436567, 0.0436567, 0.0436567, 0.0436567, 0.0436567, 0.0436567, 0.0436567, 0.0436567, 0.0436567},
	{100.5818, 0.0441199, 0.0441199, 0.0441199, 0.0441199, 0.0441199, 0.0441199, 0.0441199, 0.0441199, 0.0441199},
	{101.0848, 0.0445724, 0.0445724, 0.0445724, 0.0445724, 0.0445724, 0.0445724, 0.0445724, 0.0445724, 0.0445724},
	{101.5879, 0.0450148, 0.0450148, 0.0450148, 0.0450148, 0.0450148, 0.0450148, 0.0450148, 0.0450148, 0.0450148},
	{102.0909, 0.0454476, 0.0454476, 0.0454476, 0.0454476, 0.0454476, 0.0454476, 0.0454476, 0.0454476, 0.0454476},
	{102.5939, 0.0458714, 0.0458714, 0.0458714, 0.0458714, 0.0458714, 0.0458714, 0.0458714, 0.0458714, 0.0458714},
	{103.097, 0.0462867, 0.0462867, 0.0462867, 0.0462867, 0.0462867, 0.0462867, 0.0462867, 0.0462867, 0.0462867},
	{103.6, 0.046694, 0.046694, 0.046694, 0.046694, 0.046694, 0.046694, 0.046694, 0.046694, 0.046694},
	{104.103, 0.0470937, 0.0470937, 0.0470937, 0.0470937, 0.0470937, 0.0470937, 0.0470937, 0.0470937, 0.0470937},
	{104.6061, 0.0474862, 0.0474862, 0.0474862, 0.0474862, 0.0474862, 0.0474862, 0.0474862, 0.0474862, 0.0474862},
	{105.1091, 0.0478719, 0.0478719, 0.0478719, 0.0478719, 0.0478719, 0.0478719, 0.0478719, 0.0478719, 0.0478719},
	{105.6121, 0.0482513, 0.0482513, 0.0482513, 0.0482513, 0.0482513, 0.0482513, 0.0482513, 0.0482513, 0.0482513},
	{106.1152, 0.0486246, 0.0486246, 0.0486246, 0.0486246, 0.0486246, 0.0486246, 0.0486246, 0.0486246, 0.0486246},
	{106.6182, 0.0489922, 0.0489922, 0.0489922, 0.0489922, 0.0489922, 0.0489922, 0.0489922, 0.0489922, 0.0489922},
	{107.1212, 0.0493544, 0.0493544, 0.0493544, 0.0493544, 0.0493544, 0.0493544, 0.0493544, 0.0493544, 0.0493544},
	{107.6242, 0.0497115, 0.0497115, 0.0497115, 0.0497115, 0.0497115, 0.0497115, 0.0497115, 0.0497115, 0.0497115},
	{108.1273, 0.0500639, 0.0500639, 0.0500639, 0.0500639, 0.0500639, 0.0500639, 0.0500639, 0.0500639, 0.0500639},
	{108.6303, 0.0504116, 0.0504116, 0.0504116, 0.0504116, 0.0504116, 0.0504116, 0.0504116, 0.0504116, 0.0504116},
	{109.1333, 0.0507551, 0.0507551, 0.0507551, 0.0507551, 0.0507551, 0.0507551, 0.0507551, 0.0507551, 0.0507551},
	{109.6364, 0.0510946, 0.0510946, 0.0510946, 0.0510946, 0.0510946, 0.0510946, 0.0510946, 0.0510946, 0.0510946},
	{110.1394, 0.0514302, 0.0514302, 0.0514302, 0.0514302, 0.0514302, 0.0514302, 0.0514302, 0.0514302, 0.0514302},
	{110.6424, 0.0517622, 0.0517622, 0.0517622, 0.0517622, 0.0517622, 0.0517622, 0.0517622, 0.0517622, 0.0517622},
	{111.1455, 0.0520908, 0.0520908, 0.0520908, 0.0520908, 0.0520908, 0.0520908, 0.0520908, 0.0520908, 0.0520908},
	{111.6485, 0.0524162, 0.0524162, 0.0524162, 0.0524162, 0.0524162, 0.0524162, 0.0524162, 0.0524162, 0.0524162},
	{112.1515, 0.0527385, 0.0527385, 0.0527385, 0.0527385, 0.0527385, 0.0527385, 0.0527385, 0.0527385, 0.0527385},
	{112.6545, 0.053058, 0.053058, 0.053058, 0.053058, 0.053058, 0.053058, 0.053058, 0.053058, 0.053058},
	{113.1576, 0.0533748, 0.0533748, 0.0533748, 0.0533748, 0.0533748, 0.0533748, 0.0533748, 0.0533748, 0.0533748},
	{113.6606, 0.0536889, 0.0536889, 0.0536889, 0.0536889, 0.0536889, 0.0536889, 0.0536889, 0.0536889, 0.0536889},
	{114.1636, 0.0540007, 0.0540007, 0.0540007, 0.0540007, 0.0540007, 0.0540007, 0.0540007, 0.0540007, 0.0540007},
	{114.6667, 0.0543102, 0.0543102, 0.0543102, 0.0543102, 0.0543102, 0.0543102, 0.0543102, 0.0543102, 0.0543102},
	{115.1697, 0.0546175, 0.0546175, 0.0546175, 0.0546175, 0.0546175, 0.0546175, 0.0546175, 0.0546175, 0.0546175},
	{115.6727, 0.0549228, 0.0549228, 0.0549228, 0.0549228, 0.0549228, 0.0549228, 0.0549228, 0.0549228, 0.0549228},
	{116.1758, 0.0552262, 0.0552262, 0.0552262, 0.0552262, 0.0552262, 0.0552262, 0.0552262, 0.0552262, 0.0552262},
	{116.6788, 0.0555277, 0.0555277, 0.0555277, 0.0555277, 0.0555277, 0.0555277, 0.0555277, 0.0555277, 0.0555277},
	{117.1818, 0.0558275, 0.0558275, 0.0558275, 0.0558275, 0.0558275, 0.0558275, 0.0558275, 0.0558275, 0.0558275},
	{117.6848, 0.0561257, 0.0561257, 0.0561257, 0.0561257, 0.0561257, 0.0561257, 0.0561257, 0.0561257, 0.0561257},
	{118.1879, 0.0564224, 0.0564224, 0.0564224, 0.0564224, 0.0564224, 0.0564224, 0.0564224, 0.0564224, 0.0564224},
	{118.6909, 0.0567176, 0.0567176, 0.0567176, 0.0567176, 0.0567176, 0.0567176, 0.0567176, 0.0567176, 0.0567176},
	{119.1939, 0.0570115, 0.0570115, 0.0570115, 0.0570115, 0.0570115, 0.0570115, 0.0570115, 0.0570115, 0.0570115},
	{119.697, 0.0573041, 0.0573041, 0.0573041, 0.0573041, 0.0573041, 0.0573041, 0.0573041, 0.0573041, 0.0573041},
	{120.2, 0.0575954, 0.0575954, 0.0575954, 0.0575954, 0.0575954, 0.0575954, 0.0575954, 0.0575954, 0.0575954},
	{120.703, 0.0578856, 0.0578856, 0.0578856, 0.0578856, 0.0578856, 0.0578856, 0.0578856, 0.0578856, 0.0578856},
	{121.2061, 0.0581747, 0.0581747, 0.0581747, 0.0581747, 0.0581747, 0.0581747, 0.0581747, 0.0581747, 0.0581747},
	{121.7091, 0.0584628, 0.0584628, 0.0584628, 0.0584628, 0.0584628, 0.0584628, 0.0584628, 0.0584628, 0.0584628},
	{122.2121, 0.0587499, 0.0587499, 0.0587499, 0.0587499, 0.0587499, 0.0587499, 0.0587499, 0.0587499, 0.0587499},
	{122.7152, 0.0590361, 0.0590361, 0.0590361, 0.0590361, 0.0590361, 0.0590361, 0.0590361, 0.0590361, 0.0590361},
	{123.2182, 0.0593215, 0.0593215, 0.0593215, 0.0593215, 0.0593215, 0.0593215, 0.0593215, 0.0593215, 0.0593215},
	{123.7212, 0.059606, 0.059606, 0.059606, 0.059606, 0.059606, 0.059606, 0.059606, 0.059606, 0.059606},
	{124.2242, 0.0598897, 0.0598897, 0.0598897, 0.0598897, 0.0598897, 0.0598897, 0.0598897, 0.0598897, 0.0598897},
	{124.7273, 0.0601727, 0.0601727, 0.0601727, 0.0601727, 0.0601727, 0.0601727, 0.0601727, 0.0601727, 0.0601727},
	{125.2303, 0.0604551, 0.0604551, 0.0604551, 0.0604551, 0.0604551, 0.0604551, 0.0604551, 0.0604551, 0.0604551},
	{125.7333, 0.0607367, 0.0607367, 0.0607367, 0.0607367, 0.0607367, 0.0607367, 0.0607367, 0.0607367, 0.0607367},
	{126.2364, 0.0610178, 0.0610178, 0.0610178, 0.0610178, 0.0610178, 0.0610178, 0.0610178, 0.0610178, 0.0610178},
	{126.7394, 0.0612983, 0.0612983, 0.0612983, 0.0612983, 0.0612983, 0.0612983, 0.0612983, 0.0612983, 0.0612983},
	{127.2424, 0.0615782, 0.0615782, 0.0615782, 0.0615782, 0.0615782, 0.0615782, 0.0615782, 0.0615782, 0.0615782},
	{127.7455, 0.0618576, 0.0618576, 0.0618576, 0.0618576, 0.0618576, 0.0618576, 0.0618576, 0.0618576, 0.0618576},
	{128.2485, 0.0621366, 0.0621366, 0.0621366, 0.0621366, 0.0621366, 0.0621366, 0.0621366, 0.0621366, 0.0621366},
	{128.7515, 0.062415, 0.062415, 0.062415, 0.062415, 0.062415, 0.062415, 0.062415, 0.062415, 0.062415},
	{129.2545, 0.0626931, 0.0626931, 0.0626931, 0.0626931, 0.0626931, 0.0626931, 0.0626931, 0.0626931, 0.0626931},
	{129.7576, 0.0629707, 0.0629707, 0.0629707, 0.0629707, 0.0629707, 0.0629707, 0.0629707, 0.0629707, 0.0629707},
	{130.2606, 0.0632479, 0.0632479, 0.0632479, 0.0632479, 0.0632479, 0.0632479, 0.0632479, 0.0632479, 0.0632479},
	{130.7636, 0.0635248, 0.0635248, 0.0635248, 0.0635248, 0.0635248, 0.0635248, 0.0635248, 0.0635248, 0.0635248},
	{131.2667, 0.0638013, 0.0638013, 0.0638013, 0.0638013, 0.0638013, 0.0638013, 0.0638013, 0.0638013, 0.0638013},
	{131.7697, 0.0640775, 0.0640775, 0.0640775, 0.0640775, 0.0640775, 0.0640775, 0.0640775, 0.0640775, 0.0640775},
	{132.2727, 0.0643534, 0.0643534, 0.0643534, 0.0643534, 0.0643534, 0.0643534, 0.0643534, 0.0643534, 0.0643534},
	{132.7758, 0.064629, 0.064629, 0.064629, 0.064629, 0.064629, 0.064629, 0.064629, 0.064629, 0.064629},
	{133.2788, 0.0649043, 0.0649043, 0.0649043, 0.0649043, 0.0649043, 0.0649043, 0.0649043, 0.0649043, 0.0649043},
	{133.7818, 0.0651794, 0.0651794, 0.0651794, 0.0651794, 0.0651794, 0.0651794, 0.0651794, 0.0651794, 0.0651794},
	{134.2848, 0.0654542, 0.0654542, 0.0654542, 0.0654542, 0.0654542, 0.0654542, 0.0654542, 0.0654542, 0.0654542},
	{134.7879, 0.0657288, 0.0657288, 0.0657288, 0.0657288, 0.0657288, 0.0657288, 0.0657288, 0.0657288, 0.0657288},
	{135.2909, 0.0660031, 0.0660031, 0.0660031, 0.0660031, 0.0660031, 0.0660031, 0.0660031, 0.0660031, 0.0660031},
	{135.7939, 0.0662773, 0.0662773, 0.0662773, 0.0662773, 0.0662773, 0.0662773, 0.0662773, 0.0662773, 0.0662773},
	{136.297, 0.0665512, 0.0665512, 0.0665512, 0.0665512, 0.0665512, 0.0665512, 0.0665512, 0.0665512, 0.0665512},
	{136.8, 0.066825, 0.066825, 0.066825, 0.066825, 0.066825, 0.066825, 0.066825, 0.066825, 0.066825},
}
