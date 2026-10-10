package simulator

import (
	"encoding/json"
	"math"
	"sync"
	"testing"
)

const dtFrameS = 1.0 / tickHz

var schGoldenJS = []struct {
	unit string
	t    float64
	rho  float64
	ux   float64
}{
	{schUnitMOhmCm, 0, 0, 0},
	{schUnitMOhmCm, 10, 4.1022706353526885, 0.00005811550066749642},
	{schUnitMOhmCm, 21.9, 400.0198568367384, 0.005666947971853795},
	{schUnitMOhmCm, 22, 408.5895652173913, 0.005788352173913044},
	{schUnitMOhmCm, 25.5, 609.360366828516, 0.00863260519673731},
	{schUnitMOhmCm, 30, 606.9047960765121, 0.008597817944417255},
	{schUnitMOhmCm, 45, 431.3051960553857, 0.006110156944117965},
	{schUnitMOhmCm, 99, 222.94, 0.0031583166666666667},
	{schUnitMOhmCm, 150, 162.9896688741722, 0.002309020309050773},
	{schUnitMOhmCm, 299.7, 104.46893249085467, 0.0014799765436204414},
	{schUnitMOhmCm, 300, 104.41009966777409, 0.0014791430786268},
	{schUnitUOhmCm, 0, 0, 0},
	{schUnitUOhmCm, 10, 1.0777731687096972, 1.5268453223387377e-8},
	{schUnitUOhmCm, 21.9, 551.1326006857996, 0.000007807711843048828},
	{schUnitUOhmCm, 22, 558.4134645865578, 0.000007910857414976235},
	{schUnitUOhmCm, 25.5, 663.044666159279, 0.000009393132770589786},
	{schUnitUOhmCm, 30, 653.4162327494495, 0.000009256729963950535},
	{schUnitUOhmCm, 45, 607.4260182585194, 0.000008605201925329025},
	{schUnitUOhmCm, 99, 604.7795897616788, 0.000008567710854957117},
	{schUnitUOhmCm, 150, 640.0801367229742, 0.000009067801936908802},
	{schUnitUOhmCm, 299.7, 749.6801318066131, 0.000010620468533927019},
	{schUnitUOhmCm, 300, 749.900031280896, 0.00001062358377647936},
}

func schRelErr(got, want float64) float64 {
	if want == 0 {
		return math.Abs(got)
	}
	return math.Abs(got-want) / math.Abs(want)
}

func schQuietSession() *SchubnikovSession {
	s := NewSchubnikovSession()
	s.noisy = false
	return s
}

func schCmd(t string, payload any, seq int64) SchubnikovCommand {
	b, _ := json.Marshal(payload)
	return SchubnikovCommand{Type: t, Payload: b, Seq: seq}
}

func schStart(unit string, startK, rate float64, mode string) SchubnikovCommand {
	return schCmd(schCmdStartSweep, SchubnikovStartPayload{UnitMode: unit, StartK: startK, RateKPerS: rate, Mode: mode}, 0)
}

func schRunUntil(t *testing.T, s *SchubnikovSession, want SchubnikovPhase, maxTicks int) int {
	t.Helper()
	for i := 1; i <= maxTicks; i++ {
		f, _ := s.Tick(dtFrameS)
		if f.Phase == want {
			return i
		}
	}
	t.Fatalf("never reached %s within %d ticks", want, maxTicks)
	return 0
}

func TestParityWithJSEngine(t *testing.T) {
	for _, g := range schGoldenJS {
		rho := schRhoAt(g.unit, g.t)
		ux := schVoltageFromRho(g.unit, rho, schSampleCurrentMA)
		if e := schRelErr(rho, g.rho); e > 1e-9 {
			t.Errorf("%s ρ(%g): got %.12g want %.12g (rel err %.2e)", g.unit, g.t, rho, g.rho, e)
		}
		if e := schRelErr(ux, g.ux); e > 1e-9 {
			t.Errorf("%s Ux(%g): got %.12g want %.12g (rel err %.2e)", g.unit, g.t, ux, g.ux, e)
		}
	}
}

func TestGridNodesAgreeWithClosedForm(t *testing.T) {
	for _, u := range []string{schUnitMOhmCm, schUnitUOhmCm} {
		if len(schDatasets[u]) != schGridPoints {
			t.Fatalf("%s grid has %d points, want %d", u, len(schDatasets[u]), schGridPoints)
		}
		for i := 0; i < schGridPoints; i++ {
			T := float64(i) * schGridStepK
			if got, want := schRhoAt(u, T), schRhoModel(u, T); got != want {
				t.Fatalf("%s node %d (T=%g): grid %g != model %g", u, i, T, got, want)
			}
			if got := schRhoAt(u, T+5e-10); got != schDatasets[u][i] {
				t.Fatalf("%s node %d: ±1e-9 K lookup missed the grid", u, i)
			}
		}
	}
}

func TestSuperconductingZeroSwitch(t *testing.T) {
	if schRho1(0) != 0 || schRho2(0) != 0 {
		t.Fatal("ρ must be exactly zero deep in the superconducting state")
	}
	if schRho1(10) == 0 || schRho2(10) == 0 {
		t.Fatal("T=10 K is above the S(T)=1e-3 switch for both models")
	}
}

func TestLoweringTakesSixSecondsThenMeasures(t *testing.T) {
	s := schQuietSession()
	if f := s.Snapshot(); f.Phase != schPhaseIdle {
		t.Fatalf("new session phase = %s", f.Phase)
	}
	s.Apply(schStart(schUnitMOhmCm, 40, 10, schModeContinuous))

	prev := -1.0
	n := 0
	for ; ; n++ {
		f, send := s.Tick(dtFrameS)
		if !send {
			t.Fatal("a frame must be streamed on every tick while lowering")
		}
		if f.Phase == schPhaseMeasuring {
			if f.TemperatureK != 40 {
				t.Fatalf("measuring must start at startK, got %g", f.TemperatureK)
			}
			break
		}
		if f.Phase != schPhaseLowering {
			t.Fatalf("unexpected phase %s", f.Phase)
		}
		if f.LowerProgress < prev {
			t.Fatalf("lowerProgress went backwards: %g -> %g", prev, f.LowerProgress)
		}
		prev = f.LowerProgress
		if n > 400 {
			t.Fatal("lowering did not finish")
		}
	}
	if ticks := n + 1; ticks < 359 || ticks > 362 {
		t.Fatalf("lowering took %d ticks, want ≈360 (6 s at 60 Hz)", ticks)
	}
}

func TestContinuousSweepCompletes(t *testing.T) {
	s := schQuietSession()
	s.Apply(schStart(schUnitUOhmCm, 250, 30, schModeContinuous))
	schRunUntil(t, s, schPhaseMeasuring, 500)

	var last SchubnikovFrame
	completedFrames := 0
	for i := 0; i < 400; i++ {
		f, send := s.Tick(dtFrameS)
		if !send {
			break
		}
		last = f
		if f.Phase == schPhaseCompleted {
			completedFrames++
		}
		if f.TemperatureK > schTMaxK {
			t.Fatalf("T overshot %g", f.TemperatureK)
		}
	}
	if last.Phase != schPhaseCompleted || last.TemperatureK != schTMaxK {
		t.Fatalf("final frame = %+v", last)
	}
	if completedFrames != 1 {
		t.Fatalf("the COMPLETED frame must be streamed exactly once, got %d", completedFrames)
	}
	if _, send := s.Tick(dtFrameS); send {
		t.Fatal("no frames after completion")
	}
}

func TestDiscreteStepAdvancesToNextGridNodeAndStreamsIt(t *testing.T) {
	s := schQuietSession()
	s.Apply(schStart(schUnitMOhmCm, 100, 10, schModeDiscrete))
	schRunUntil(t, s, schPhaseMeasuring, 500)

	for i := 0; i < 30; i++ {
		if _, send := s.Tick(dtFrameS); send {
			t.Fatal("discrete mode must be silent between steps")
		}
	}

	want := 102.0
	for step := 0; step < 3; step++ {
		s.Apply(schCmd(schCmdStep, struct{}{}, int64(10+step)))
		f, send := s.Tick(dtFrameS)
		if !send {
			t.Fatal("CMD_STEP must produce a frame even though no time elapsed")
		}
		if f.TemperatureK != want || f.Rho != schRhoAt(schUnitMOhmCm, want) {
			t.Fatalf("step %d: T=%g ρ=%g, want T=%g", step, f.TemperatureK, f.Rho, want)
		}
		if math.Mod(f.TemperatureK, schGridStepK) != 0 {
			t.Fatalf("T=%g is not a grid node", f.TemperatureK)
		}
		want += schGridStepK
	}

	for i := 0; i < 100; i++ {
		s.Apply(schCmd(schCmdStep, struct{}{}, 100))
	}
	f, send := s.Tick(dtFrameS)
	if !send || f.Phase != schPhaseCompleted || f.TemperatureK != schTMaxK {
		t.Fatalf("expected COMPLETED at 300 K, got %+v (send=%v)", f, send)
	}
}

func TestStepIgnoredOutsideDiscreteMeasuring(t *testing.T) {
	s := schQuietSession()
	s.Apply(schCmd(schCmdStep, struct{}{}, 1))
	if f := s.Snapshot(); f.Phase != schPhaseIdle || f.TemperatureK != 0 {
		t.Fatalf("step in IDLE changed state: %+v", f)
	}
	s.Apply(schStart(schUnitMOhmCm, 0, 10, schModeContinuous))
	schRunUntil(t, s, schPhaseMeasuring, 500)
	before := s.Snapshot().TemperatureK
	s.Apply(schCmd(schCmdStep, struct{}{}, 2))
	if s.Snapshot().TemperatureK != before {
		t.Fatal("CMD_STEP must be ignored in continuous mode")
	}
}

func TestResetStopAndUnitModeRules(t *testing.T) {
	s := schQuietSession()
	s.Apply(schStart(schUnitMOhmCm, 20, 10, schModeContinuous))
	schRunUntil(t, s, schPhaseMeasuring, 500)

	s.Apply(schCmd(schCmdSetUnitMode, map[string]string{"unitMode": schUnitUOhmCm}, 1))
	if s.Snapshot().UnitMode != schUnitMOhmCm {
		t.Fatal("unit mode changed mid-sweep")
	}

	s.Apply(schStart(schUnitUOhmCm, 0, 30, schModeDiscrete))
	if f := s.Snapshot(); f.UnitMode != schUnitMOhmCm || f.Phase != schPhaseMeasuring {
		t.Fatalf("second START was not ignored: %+v", f)
	}

	for _, c := range []string{schCmdReset, schCmdStop} {
		s.Apply(schStart(schUnitMOhmCm, 20, 10, schModeContinuous))
		s.Apply(schCmd(c, struct{}{}, 2))
		f, send := s.Tick(dtFrameS)
		if !send || f.Phase != schPhaseIdle || f.LowerProgress != 0 || f.Timestamp != 0 || f.Rho != 0 {
			t.Fatalf("%s: want a blank IDLE frame, got %+v (send=%v)", c, f, send)
		}
		s.Apply(schStart(schUnitMOhmCm, 20, 10, schModeContinuous))
		schRunUntil(t, s, schPhaseMeasuring, 500)
	}

	s.Apply(schCmd(schCmdReset, struct{}{}, 3))
	s.Apply(schCmd(schCmdSetUnitMode, map[string]string{"unitMode": schUnitUOhmCm}, 4))
	if s.Snapshot().UnitMode != schUnitUOhmCm {
		t.Fatal("unit change in IDLE must be accepted")
	}
	s.Apply(schCmd(schCmdSetUnitMode, map[string]string{"unitMode": "bogus"}, 5))
	if s.Snapshot().UnitMode != schUnitUOhmCm {
		t.Fatal("invalid unit must be rejected")
	}
}

func TestParametersAreClamped(t *testing.T) {
	s := schQuietSession()
	s.Apply(schCmd(schCmdSetCurrent, map[string]float64{"currentA": 999}, 1))
	if got := s.Snapshot().SolenoidCurrentA; math.Abs(got-schMaxSolenoidA) > 1e-12 {
		t.Fatalf("solenoid current %g not clamped to %g", got, schMaxSolenoidA)
	}
	s.Apply(schCmd(schCmdSetCurrent, map[string]float64{"currentA": -3}, 2))
	if s.Snapshot().SolenoidCurrentA != 0 {
		t.Fatal("negative current must clamp to 0")
	}
	s.Apply(schStart(schUnitMOhmCm, 9999, 1000, schModeContinuous))
	if s.startK != schMaxStartK || s.rate != schMaxRate {
		t.Fatalf("startK=%g rate=%g not clamped", s.startK, s.rate)
	}
}

func TestAckEchoAndRejectedCommandsStillAnswer(t *testing.T) {
	s := schQuietSession()
	s.Tick(dtFrameS)
	if _, send := s.Tick(dtFrameS); send {
		t.Fatal("idle session must be quiet")
	}
	s.Apply(schCmd(schCmdStep, struct{}{}, 7))
	f, send := s.Tick(dtFrameS)
	if !send || f.Ack != 7 {
		t.Fatalf("want a frame with ack=7, got %+v (send=%v)", f, send)
	}
	s.Apply(schCmd(schCmdSetCurrent, map[string]float64{"currentA": 2}, 5))
	if f, _ := s.Tick(dtFrameS); f.Ack != 7 {
		t.Fatalf("ack went backwards: %d", f.Ack)
	}
}

func TestNoiseIsGaussianWithSpecifiedSigma(t *testing.T) {
	s := NewSchubnikovSession()
	s.Apply(schStart(schUnitMOhmCm, 150, 1, schModeDiscrete))
	schRunUntil(t, s, schPhaseMeasuring, 500)
	ideal := schVoltageFromRho(schUnitMOhmCm, schRhoAt(schUnitMOhmCm, 150), schSampleCurrentMA)

	const n = 40000
	var sum, sum2 float64
	within1 := 0
	for i := 0; i < n; i++ {
		e := (s.Snapshot().VoltageUxV - ideal) / ideal
		sum += e
		sum2 += e * e
		if math.Abs(e) < schNoiseRelSigma {
			within1++
		}
	}
	mean := sum / n
	std := math.Sqrt(sum2/n - mean*mean)
	if math.Abs(mean) > 5e-5 {
		t.Errorf("noise mean %.2e not ≈ 0", mean)
	}
	if std < 0.95*schNoiseRelSigma || std > 1.05*schNoiseRelSigma {
		t.Errorf("relative noise σ = %.3e, want ≈ %.1e", std, schNoiseRelSigma)
	}
	if frac := float64(within1) / n; frac < 0.66 || frac > 0.70 {
		t.Errorf("%.1f %% of samples inside ±1σ, want ≈ 68 %%", 100*frac)
	}
}

func TestAdapterSpeaksTheStateEnvelope(t *testing.T) {
	x := NewSchubnikovSimulator()
	x.sess.noisy = false

	out, send := x.Tick(dtFrameS)
	env, ok := out.(SchubnikovEnvelope)
	if !send || !ok || env.Type != EvtState {
		t.Fatalf("want a STATE envelope, got %#v (send=%v)", out, send)
	}
	if _, ok := env.Payload.(SchubnikovFrame); !ok {
		t.Fatalf("payload is %T, want SchubnikovFrame", env.Payload)
	}

	raw := json.RawMessage(`{"type":"CMD_START_SWEEP","seq":3,"payload":{"unitMode":"uOhm_cm","startK":10,"rateKPerS":20,"mode":"continuous","solenoidCurrentA":1.5}}`)
	x.HandleMessage(schCmdStartSweep, raw)
	out, send = x.Tick(dtFrameS)
	f := out.(SchubnikovEnvelope).Payload.(SchubnikovFrame)
	if !send || f.Phase != schPhaseLowering || f.UnitMode != schUnitUOhmCm || f.SolenoidCurrentA != 1.5 || f.Ack != 3 {
		t.Fatalf("START did not take effect: %+v", f)
	}

	x.HandleMessage(schCmdReset, json.RawMessage(`{"cmd":"CMD_RESET","seq":4}`))
	out, _ = x.Tick(dtFrameS)
	if f := out.(SchubnikovEnvelope).Payload.(SchubnikovFrame); f.Phase != schPhaseIdle || f.Ack != 4 {
		t.Fatalf("legacy RESET failed: %+v", f)
	}

	b, _ := json.Marshal(env)
	var generic map[string]any
	_ = json.Unmarshal(b, &generic)
	payload := generic["payload"].(map[string]any)
	for _, k := range []string{"phase", "unitMode", "timestamp", "lowerProgress", "temperatureK", "rho",
		"voltageUxV", "currentMA", "isSuperconducting", "solenoidCurrentA", "ack"} {
		if _, ok := payload[k]; !ok {
			t.Errorf("STATE payload lacks %q", k)
		}
	}
	if generic["type"] != "STATE" {
		t.Errorf("envelope type = %v", generic["type"])
	}
}

func TestConcurrentApplyAndTick(t *testing.T) {
	s := NewSchubnikovSession()
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			s.Apply(schCmd(schCmdSetCurrent, map[string]float64{"currentA": float64(i%10) / 2}, int64(i)))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			s.Apply(schStart(schUnitMOhmCm, 0, 30, schModeContinuous))
			s.Apply(schCmd(schCmdReset, struct{}{}, int64(i)))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 5000; i++ {
			s.Tick(dtFrameS)
			_ = s.Snapshot()
		}
	}()
	wg.Wait()
}
