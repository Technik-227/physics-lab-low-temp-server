package audit

import (
	"encoding/json"

	"physics-lab-server/simulator"
)

type drainer interface{ DrainEvents() []any }
type flusher interface{ FlushCommands() (any, bool) }

type Step struct {
	Frame  any
	Events []any
}

type Scenario struct {
	Name  string
	Route string
	Mk    func() simulator.LabSimulator
	Cmds  []string
	Ticks int
}

func (sc Scenario) Capture() []Step {
	sim := sc.Mk()
	var out []Step
	for _, c := range sc.Cmds {
		var h struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(c), &h)
		sim.HandleMessage(h.Type, json.RawMessage(c))
		var st Step
		if f, ok := sim.(flusher); ok {
			if fr, send := f.FlushCommands(); send {
				st.Frame = fr
			}
		}
		if d, ok := sim.(drainer); ok {
			st.Events = d.DrainEvents()
		}
		out = append(out, st)
	}
	for i := 0; i < sc.Ticks; i++ {
		var st Step
		if fr, send := sim.Tick(1.0 / 60); send {
			st.Frame = fr
		}
		if d, ok := sim.(drainer); ok {
			st.Events = d.DrainEvents()
		}
		out = append(out, st)
	}
	return out
}

func schub() simulator.LabSimulator { return simulator.NewSchubnikovSimulator() }

const idleTicks = 60 * 60

func Scenarios() []Scenario {
	return []Scenario{
		{"lab4 field: idle 60 s", "/ws/field", simulator.NewFieldSimulator, nil, idleTicks},
		{"lab4 field: default sweep (100 pts)", "/ws/field", simulator.NewFieldSimulator,
			[]string{`{"type":"CMD_START_SWEEP","fieldOe":15000,"angleDeg":30,"rateKmin":150}`}, 60 * 22},
		{"lab4 field: LOAD_CURVE 8 angles (dataset grid)", "/ws/field", simulator.NewFieldSimulator,
			[]string{`{"type":"CMD_LOAD_CURVE","fieldOe":15000,"anglesDeg":[0,5,10,20,30,45,60,90]}`}, 60},
		{"lab4 field: LOAD_CURVE 16 angles, stepK 0.25 (worst case)", "/ws/field", simulator.NewFieldSimulator,
			[]string{`{"type":"CMD_LOAD_CURVE","fromK":80,"toK":140,"stepK":0.25,"anglesDeg":[0,5,10,15,20,25,30,35,40,45,50,55,60,70,80,90]}`}, 60},
		{"lab1 schubnikov: idle 60 s", "/ws/schubnikov", schub, nil, idleTicks},
		{"lab1 schubnikov: full sweep (6 s lower + 100 pts)", "/ws/schubnikov", schub,
			[]string{`{"type":"CMD_SET_FIELD","payload":{"fieldH":9},"seq":1}`, `{"type":"CMD_START_SWEEP","payload":{"curve":3,"mode":"continuous"},"seq":2}`}, 60 * 40},
		{"lab2 thermal: idle 60 s", "/ws/thermal", simulator.NewThermalSimulator, nil, idleTicks},
		{"lab2 thermal: GET_CURVE + full sweep", "/ws/thermal", simulator.NewThermalSimulator,
			[]string{`{"type":"CMD_GET_CURVE","seq":1}`, `{"type":"CMD_START_SWEEP","payload":{"curve":1,"mode":"continuous"},"seq":2}`}, 60 * 40},
		{"pressure (hydraulic): idle 60 s", "/ws/pressure", simulator.NewPressureSimulator, nil, idleTicks},
		{"pressure (hydraulic): sweep 60 s", "/ws/pressure", simulator.NewPressureSimulator,
			[]string{`{"type":"SET_PRESSURE","pressureKbar":12.5}`, `{"type":"START_SWEEP","fromK":150,"toK":4.2,"rateKmin":600}`}, idleTicks},
		{"yprbco: idle 60 s", "/ws/yprbco", simulator.NewYPrBCOSimulator, nil, idleTicks},
		{"yprbco: sweep 60 s", "/ws/yprbco", simulator.NewYPrBCOSimulator,
			[]string{`{"type":"CMD_START_SWEEP","sampleIndex":3,"fromK":120,"toK":4.2,"rateKmin":600}`}, idleTicks},
		{"fluctuation: idle 60 s", "/ws/fluctuation", simulator.NewFluctuationSimulator, nil, idleTicks},
	}
}
