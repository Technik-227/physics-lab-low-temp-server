package simulator

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

func extractChannel(payload, key string) (string, bool) {
	prefix := key + ":"
	for _, line := range strings.Split(payload, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			return strings.TrimPrefix(line, prefix), true
		}
	}
	return "", false
}

func ParseXPayload(payload string) ([]float64, error) {
	body, ok := extractChannel(payload, "x")
	if !ok {
		return nil, fmt.Errorf("invalid payload prefix (want \"x:\")")
	}
	raw := strings.Split(body, "#")
	if len(raw) != curvePointCount {
		return nil, fmt.Errorf("expected %d values, got %d", curvePointCount, len(raw))
	}
	xVals := make([]float64, len(raw))
	for i, s := range raw {
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return nil, fmt.Errorf("value %d: %w", i+1, err)
		}
		if math.IsNaN(v) || math.IsInf(v, 0) || v < curveMinK || v > curveMaxK {
			return nil, fmt.Errorf("value %d out of range [%g, %g] K: %g", i+1, curveMinK, curveMaxK, v)
		}
		xVals[i] = v
	}
	return xVals, nil
}

func FormatYPayload(yVals []float64) string {
	var b strings.Builder
	b.Grow(2 + len(yVals)*12)
	b.WriteString("y:")
	for i, v := range yVals {
		if i > 0 {
			b.WriteByte('#')
		}
		b.WriteString(formatBufferValue(v))
	}
	return b.String()
}
