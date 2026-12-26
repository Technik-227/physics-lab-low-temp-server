package wire

import (
	"math"
	"sort"
)

func LTTBIndices(x, y []float64, threshold int) []int {
	n := len(x)
	if len(y) < n {
		n = len(y)
	}
	if threshold >= n || threshold < 3 {
		return allIndices(n)
	}
	out := make([]int, 0, threshold)
	out = append(out, 0)
	every := float64(n-2) / float64(threshold-2)
	a := 0
	for i := 0; i < threshold-2; i++ {
		avgStart := int(math.Floor(float64(i+1)*every)) + 1
		avgEnd := int(math.Floor(float64(i+2)*every)) + 1
		if avgEnd > n {
			avgEnd = n
		}
		var avgX, avgY float64
		for j := avgStart; j < avgEnd; j++ {
			avgX += x[j]
			avgY += y[j]
		}
		cnt := float64(avgEnd - avgStart)
		avgX, avgY = avgX/cnt, avgY/cnt

		from := int(math.Floor(float64(i)*every)) + 1
		to := int(math.Floor(float64(i+1)*every)) + 1
		maxArea, next := -1.0, from
		for j := from; j < to; j++ {
			area := math.Abs((x[a]-avgX)*(y[j]-y[a])-(x[a]-x[j])*(avgY-y[a])) * 0.5
			if area > maxArea {
				maxArea, next = area, j
			}
		}
		out = append(out, next)
		a = next
	}
	return append(out, n-1)
}

func StrideIndices(n, threshold int) []int {
	if threshold >= n || threshold < 2 {
		return allIndices(n)
	}
	out := make([]int, threshold)
	for i := range out {
		out[i] = int(math.Round(float64(i) * float64(n-1) / float64(threshold-1)))
	}
	return out
}

func UnionLTTB(x []float64, ys [][]float64, threshold int) []int {
	if threshold >= len(x) || threshold < 3 || len(ys) == 0 {
		return allIndices(len(x))
	}
	set := map[int]struct{}{}
	for _, y := range ys {
		for _, i := range LTTBIndices(x, y, threshold) {
			set[i] = struct{}{}
		}
	}
	out := make([]int, 0, len(set))
	for i := range set {
		out = append(out, i)
	}
	sort.Ints(out)
	return out
}

func Pick(v []float64, idx []int) []float64 {
	out := make([]float64, len(idx))
	for i, j := range idx {
		out[i] = v[j]
	}
	return out
}

func allIndices(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}
