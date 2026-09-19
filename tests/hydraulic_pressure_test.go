package simulator

import (
	"encoding/json"
	"math"
	"testing"
)

func TestComputeRhoC_SuperconductingBelowTc(t *testing.T) {
	samples := buildSamples()
	for _, s := range samples {
		if s.TcK <= 0 {
			continue
		}
		rho, regime, isSC := computeRhoC(s, s.TcK)
		if !isSC {
			t.Errorf("sample %d: expected superconducting at T=Tc=%.1fK, got isSC=false", s.ID, s.TcK)
		}
		if regime != RegimeSC {
			t.Errorf("sample %d: expected RegimeSC at T=Tc, got %s", s.ID, regime)
		}
		if rho != 0 {
			t.Errorf("sample %d: expected rho=0 in SC state, got %v", s.ID, rho)
		}

		rhoBelow, regimeBelow, isSCBelow := computeRhoC(s, s.TcK*0.5)
		if !isSCBelow || regimeBelow != RegimeSC || rhoBelow != 0 {
			t.Errorf("sample %d: expected SC well below Tc, got rho=%v regime=%s isSC=%v",
				s.ID, rhoBelow, regimeBelow, isSCBelow)
		}
	}
}

func TestComputeRhoC_TransitionRegime(t *testing.T) {
	samples := buildSamples()
	for _, s := range samples {
		if s.TcK <= 0 {
			continue
		}
		width := transitionWidthK(s.X)
		midTransition := s.TcK + width/2

		rho, regime, isSC := computeRhoC(s, midTransition)
		if isSC {
			t.Errorf("sample %d: expected non-SC mid-transition (T=%.2fK), got isSC=true", s.ID, midTransition)
		}
		if regime != RegimeTransition {
			t.Errorf("sample %d: expected RegimeTransition at T=Tc+width/2, got %s", s.ID, regime)
		}
		if rho <= 0 {
			t.Errorf("sample %d: expected rho>0 mid-transition, got %v", s.ID, rho)
		}

		normalRho := normalStateRho(s, midTransition)
		if rho >= normalRho {
			t.Errorf("sample %d: mid-transition rho (%v) should be less than full normal-state rho (%v)",
				s.ID, rho, normalRho)
		}
	}
}

func TestComputeRhoC_NormalStateAboveTransition(t *testing.T) {
	samples := buildSamples()
	for _, s := range samples {
		width := transitionWidthK(s.X)
		wellAbove := s.TcK + width + 20

		rho, regime, isSC := computeRhoC(s, wellAbove)
		if isSC {
			t.Errorf("sample %d: expected non-SC well above transition, got isSC=true", s.ID)
		}
		if rho <= 0 || math.IsInf(rho, 0) || math.IsNaN(rho) {
			t.Errorf("sample %d: expected finite positive rho above transition, got %v", s.ID, rho)
		}

		wantRegime := RegimePseudogap
		if s.HasVRH && wellAbove < s.TCrossK {
			wantRegime = RegimeVRH
		}
		if regime != wantRegime {
			t.Errorf("sample %d: expected regime %s at T=%.1fK, got %s", s.ID, wantRegime, wellAbove, regime)
		}
	}
}

func TestComputeRhoC_VRHBelowCrossoverForDopedSamples(t *testing.T) {
	samples := buildSamples()
	for _, s := range samples {
		if !s.HasVRH {
			continue
		}
		width := transitionWidthK(s.X)
		lowerBound := s.TcK + width + 1
		if lowerBound >= s.TCrossK {
			t.Fatalf("sample %d: fixture invariant broken, Tc+width (%.2f) >= TCrossK (%.2f)",
				s.ID, lowerBound, s.TCrossK)
		}
		tMid := (lowerBound + s.TCrossK) / 2

		_, regime, isSC := computeRhoC(s, tMid)
		if isSC {
			t.Errorf("sample %d: expected non-SC in VRH window, got isSC=true", s.ID)
		}
		if regime != RegimeVRH {
			t.Errorf("sample %d: expected RegimeVRH at T=%.2fK (between transition and crossover), got %s",
				s.ID, tMid, regime)
		}
	}
}

func TestComputeRhoC_ContinuousAtTc(t *testing.T) {
	samples := buildSamples()
	const eps = 1e-6
	for _, s := range samples {
		if s.TcK <= 0 {
			continue
		}
		rhoAt, _, _ := computeRhoC(s, s.TcK)
		rhoJustAbove, _, _ := computeRhoC(s, s.TcK+eps)

		if rhoAt != 0 {
			t.Fatalf("sample %d: rho at Tc should be exactly 0, got %v", s.ID, rhoAt)
		}
		if rhoJustAbove > 1e-3 {
			t.Errorf("sample %d: rho just above Tc should be ~0 (continuous), got %v", s.ID, rhoJustAbove)
		}
	}
}

func TestComputeRhoC_ContinuousAtTransitionUpperEdge(t *testing.T) {
	samples := buildSamples()
	for _, s := range samples {
		if s.TcK <= 0 {
			continue
		}
		width := transitionWidthK(s.X)
		upperEdge := s.TcK + width

		rhoInside, _, _ := computeRhoC(s, upperEdge-1e-6)
		rhoOutside, _, _ := computeRhoC(s, upperEdge+1e-6)

		diff := math.Abs(rhoInside - rhoOutside)
		tolerance := 0.01 * math.Max(rhoInside, rhoOutside)
		if diff > tolerance && diff > 1e-9 {
			t.Errorf("sample %d: discontinuity at transition upper edge: inside=%v outside=%v (diff=%v > tol=%v)",
				s.ID, rhoInside, rhoOutside, diff, tolerance)
		}
	}
}

func TestSolveMottT0K_ContinuousAtCrossover(t *testing.T) {
	samples := buildSamples()
	for _, s := range samples {
		if !s.HasVRH {
			continue
		}
		rhoBelow := mottRhoMOhmCm(s.TCrossK, s.Rho0Mott, s.T0K)
		rhoAbove := pseudogapRhoMOhmCm(s.TCrossK, s.AlphaStar, s.DeltaStarEV)

		diff := math.Abs(rhoBelow - rhoAbove)
		tolerance := 1e-6 * math.Max(rhoAbove, 1)
		if diff > tolerance {
			t.Errorf("sample %d: VRH/pseudogap curves not continuous at TCrossK=%.1fK: mott=%v pseudogap=%v",
				s.ID, s.TCrossK, rhoBelow, rhoAbove)
		}
	}
}

func TestSimulator_InitialPhaseIsIdle(t *testing.T) {
	sim := NewSimulator()
	if sim.phase != PhaseIdle {
		t.Errorf("expected initial phase IDLE, got %s", sim.phase)
	}
}

func TestSimulator_SetTemperatureEntersManual(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{Type: CmdSetTemperature, TargetTK: 77})

	if sim.phase != PhaseManual {
		t.Errorf("expected phase MANUAL after CMD_SET_TEMPERATURE, got %s", sim.phase)
	}
	if sim.temperatureK != 77 {
		t.Errorf("expected temperatureK=77, got %v", sim.temperatureK)
	}
	if sim.targetTempK != 77 {
		t.Errorf("expected targetTempK=77, got %v", sim.targetTempK)
	}
}

func TestSimulator_SetTemperatureClampsToBounds(t *testing.T) {
	sim := NewSimulator()

	sim.HandleCommand(Command{Type: CmdSetTemperature, TargetTK: -50})
	if sim.temperatureK != sampleMinK {
		t.Errorf("expected clamp to sampleMinK=%v, got %v", sampleMinK, sim.temperatureK)
	}

	sim.HandleCommand(Command{Type: CmdSetTemperature, TargetTK: 10000})
	if sim.temperatureK != sampleMaxK {
		t.Errorf("expected clamp to sampleMaxK=%v, got %v", sampleMaxK, sim.temperatureK)
	}
}

func TestSimulator_StartSweepEntersSweeping(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{
		Type: CmdStartSweep, SampleIndex: 3,
		FromK: 200, ToK: 10, RateKmin: 12,
	})

	if sim.phase != PhaseSweeping {
		t.Errorf("expected phase SWEEPING, got %s", sim.phase)
	}
	if sim.sampleIndex != 3 {
		t.Errorf("expected sampleIndex=3, got %d", sim.sampleIndex)
	}
	if sim.temperatureK != 200 {
		t.Errorf("expected temperatureK to start at fromK=200, got %v", sim.temperatureK)
	}
	if sim.targetTempK != 10 {
		t.Errorf("expected targetTempK=toK=10, got %v", sim.targetTempK)
	}
	if sim.timeS != 0 {
		t.Errorf("expected timeS reset to 0 on sweep start, got %v", sim.timeS)
	}
}

func TestSimulator_StartSweepRejectsInvalidSampleIndex(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{Type: CmdSelectSample, SampleIndex: 5})
	sim.HandleCommand(Command{
		Type: CmdStartSweep, SampleIndex: 999,
		FromK: 200, ToK: 10, RateKmin: 12,
	})
	if sim.sampleIndex != 5 {
		t.Errorf("expected sampleIndex to remain 5 when an invalid index is given, got %d", sim.sampleIndex)
	}
}

func TestSimulator_StartSweepRejectsNonPositiveRate(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{Type: CmdStartSweep, FromK: 200, ToK: 10, RateKmin: -5})
	if sim.sweepRateKmin <= 0 {
		t.Errorf("expected sweepRateKmin to be floored to a positive value, got %v", sim.sweepRateKmin)
	}
}

func TestSimulator_StopReturnsToIdle(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{Type: CmdStartSweep, FromK: 200, ToK: 10, RateKmin: 12})
	sim.HandleCommand(Command{Type: CmdStop})

	if sim.phase != PhaseIdle {
		t.Errorf("expected phase IDLE after CMD_STOP, got %s", sim.phase)
	}
	if sim.targetTempK != sim.temperatureK {
		t.Errorf("expected targetTempK to freeze at current temperatureK on stop, got target=%v current=%v",
			sim.targetTempK, sim.temperatureK)
	}
}

func TestSimulator_FullTransitionSequenceIdleManualSweeping(t *testing.T) {
	sim := NewSimulator()

	if sim.phase != PhaseIdle {
		t.Fatalf("expected to start IDLE, got %s", sim.phase)
	}

	sim.HandleCommand(Command{Type: CmdSetTemperature, TargetTK: 150})
	if sim.phase != PhaseManual {
		t.Fatalf("expected MANUAL after set-temperature, got %s", sim.phase)
	}

	sim.HandleCommand(Command{Type: CmdStartSweep, FromK: 150, ToK: 4.2, RateKmin: 6})
	if sim.phase != PhaseSweeping {
		t.Fatalf("expected SWEEPING after start-sweep, got %s", sim.phase)
	}

	sim.HandleCommand(Command{Type: CmdStop})
	if sim.phase != PhaseIdle {
		t.Fatalf("expected IDLE after stop, got %s", sim.phase)
	}
}

func TestSimulator_SelectSample(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{Type: CmdSelectSample, SampleIndex: 7})
	if sim.sampleIndex != 7 {
		t.Errorf("expected sampleIndex=7, got %d", sim.sampleIndex)
	}
	if sim.currentSample().ID != 7 {
		t.Errorf("expected currentSample().ID=7, got %d", sim.currentSample().ID)
	}
}

func TestSimulator_SelectSampleRejectsOutOfRange(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{Type: CmdSelectSample, SampleIndex: 1})
	sim.HandleCommand(Command{Type: CmdSelectSample, SampleIndex: 0})
	if sim.sampleIndex != 1 {
		t.Errorf("expected sampleIndex to remain 1 for out-of-range index 0, got %d", sim.sampleIndex)
	}
	sim.HandleCommand(Command{Type: CmdSelectSample, SampleIndex: 999})
	if sim.sampleIndex != 1 {
		t.Errorf("expected sampleIndex to remain 1 for out-of-range index 999, got %d", sim.sampleIndex)
	}
}

func TestSimulator_TickAdvancesSweepTowardTarget(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{Type: CmdStartSweep, FromK: 100, ToK: 90, RateKmin: 600})

	frameAny, send := sim.Tick(1.0 / 60.0)
	if !send {
		t.Fatalf("expected Tick to request a send")
	}
	frame, ok := frameAny.(Frame)
	if !ok {
		t.Fatalf("expected Tick to return a Frame, got %T", frameAny)
	}
	if frame.TemperatureK >= 100 {
		t.Errorf("expected temperature to have decreased from 100K, got %v", frame.TemperatureK)
	}
	if frame.Phase != PhaseSweeping {
		t.Errorf("expected phase SWEEPING mid-sweep, got %s", frame.Phase)
	}
}

func TestSimulator_TickCompletesSweepAndReturnsToIdle(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{Type: CmdStartSweep, FromK: 100, ToK: 99, RateKmin: 6000})

	var frame Frame
	for i := 0; i < 600; i++ {
		frameAny, _ := sim.Tick(1.0 / 60.0)
		frame = frameAny.(Frame)
		if frame.Phase == PhaseIdle {
			break
		}
	}
	if frame.Phase != PhaseIdle {
		t.Fatalf("expected sweep to complete and return to IDLE, got %s", frame.Phase)
	}
	if math.Abs(frame.TemperatureK-99) > 1e-6 {
		t.Errorf("expected temperature to land exactly on toK=99, got %v", frame.TemperatureK)
	}
}

func TestSimulator_TickIsSuperconductingBelowTc(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{Type: CmdSelectSample, SampleIndex: 1})
	sim.HandleCommand(Command{Type: CmdSetTemperature, TargetTK: 20})

	frameAny, _ := sim.Tick(1.0 / 60.0)
	frame := frameAny.(Frame)

	if !frame.IsSuperconducting {
		t.Errorf("expected isSuperconducting=true at T=20K < Tc=91K")
	}
	if frame.RhoCMOhmCm != 0 {
		t.Errorf("expected rhoCMOhmCm=0 in SC state, got %v", frame.RhoCMOhmCm)
	}
	if frame.LnRhoC != nil {
		t.Errorf("expected LnRhoC to be nil when rho=0 (log undefined), got %v", *frame.LnRhoC)
	}
}

func TestSimulator_TickPopulatesLogFieldsInNormalState(t *testing.T) {
	sim := NewSimulator()
	sim.HandleCommand(Command{Type: CmdSelectSample, SampleIndex: 1})
	sim.HandleCommand(Command{Type: CmdSetTemperature, TargetTK: 250})

	frameAny, _ := sim.Tick(1.0 / 60.0)
	frame := frameAny.(Frame)

	if frame.IsSuperconducting {
		t.Fatalf("expected non-SC at T=250K")
	}
	if frame.LnRhoC == nil || frame.LnRhoCOverT == nil || frame.LnRhoCOverSqrtT == nil {
		t.Errorf("expected log fields to be populated in normal state")
	}
}

func TestYPrBCOHandleMessage_FlatSchema(t *testing.T) {
	sim := NewYPrBCOSimulator()
	raw := json.RawMessage(`{"type":"CMD_SET_TEMPERATURE","targetTK":77}`)
	sim.HandleMessage("CMD_SET_TEMPERATURE", raw)

	frameAny, _ := sim.Tick(1.0 / 60.0)
	frame := frameAny.(Frame)
	if frame.TemperatureK != 77 {
		t.Errorf("expected flat-schema command to set temperatureK=77, got %v", frame.TemperatureK)
	}
	if frame.Phase != PhaseManual {
		t.Errorf("expected phase MANUAL, got %s", frame.Phase)
	}
}

func TestYPrBCOHandleMessage_EnvelopeSchemaData(t *testing.T) {
	sim := NewYPrBCOSimulator()
	raw := json.RawMessage(`{"type":"CMD_SET_TEMPERATURE","data":{"targetTK":42}}`)
	sim.HandleMessage("CMD_SET_TEMPERATURE", raw)

	frameAny, _ := sim.Tick(1.0 / 60.0)
	frame := frameAny.(Frame)
	if frame.TemperatureK != 42 {
		t.Errorf("expected envelope-schema (data) command to set temperatureK=42, got %v", frame.TemperatureK)
	}
}

func TestYPrBCOHandleMessage_EnvelopeSchemaPayload(t *testing.T) {
	sim := NewYPrBCOSimulator()
	raw := json.RawMessage(`{"type":"CMD_SET_TEMPERATURE","payload":{"targetTK":33}}`)
	sim.HandleMessage("CMD_SET_TEMPERATURE", raw)

	frameAny, _ := sim.Tick(1.0 / 60.0)
	frame := frameAny.(Frame)
	if frame.TemperatureK != 33 {
		t.Errorf("expected envelope-schema (payload) command to set temperatureK=33, got %v", frame.TemperatureK)
	}
}

func TestYPrBCOHandleMessage_UnprefixedCommandType(t *testing.T) {
	sim := NewYPrBCOSimulator()
	raw := json.RawMessage(`{"type":"SET_TEMPERATURE","targetTK":55}`)
	sim.HandleMessage("SET_TEMPERATURE", raw)

	frameAny, _ := sim.Tick(1.0 / 60.0)
	frame := frameAny.(Frame)
	if frame.TemperatureK != 55 {
		t.Errorf("expected unprefixed command type to be normalized and handled, got temperatureK=%v", frame.TemperatureK)
	}
}

func TestYPrBCOHandleMessage_MalformedPayloadDoesNotPanic(t *testing.T) {
	sim := NewYPrBCOSimulator()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("HandleMessage panicked on malformed input: %v", r)
		}
	}()
	sim.HandleMessage("CMD_SET_TEMPERATURE", json.RawMessage(`{not valid json`))
	sim.HandleMessage("CMD_UNKNOWN_COMMAND", json.RawMessage(`{"type":"CMD_UNKNOWN_COMMAND"}`))
}

func TestExtractPayload(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"data envelope", `{"type":"X","data":{"a":1}}`, `{"a":1}`},
		{"payload envelope", `{"type":"X","payload":{"a":2}}`, `{"a":2}`},
		{"flat", `{"type":"X","a":3}`, `{"type":"X","a":3}`},
		{"null data falls through to flat", `{"type":"X","data":null,"a":4}`, `{"type":"X","data":null,"a":4}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractPayload(json.RawMessage(tc.raw))
			var gotVal, wantVal any
			if err := json.Unmarshal(got, &gotVal); err != nil {
				t.Fatalf("result is not valid JSON: %v", err)
			}
			if err := json.Unmarshal([]byte(tc.want), &wantVal); err != nil {
				t.Fatalf("test case want is not valid JSON: %v", err)
			}
			gotJSON, _ := json.Marshal(gotVal)
			wantJSON, _ := json.Marshal(wantVal)
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("ExtractPayload(%s) = %s, want %s", tc.raw, got, tc.want)
			}
		})
	}
}

func TestNormalizeCmdType(t *testing.T) {
	cases := map[string]string{
		"CMD_SET_TEMPERATURE": "SET_TEMPERATURE",
		"SET_TEMPERATURE":     "SET_TEMPERATURE",
		"cmd_set_temperature": "SET_TEMPERATURE",
		"  CMD_STOP  ":        "STOP",
	}
	for in, want := range cases {
		if got := NormalizeCmdType(in); got != want {
			t.Errorf("NormalizeCmdType(%q) = %q, want %q", in, got, want)
		}
	}
}