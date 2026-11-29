package main

import (
	"encoding/json"
	"testing"

	"physics-lab-server/simulator"
)

// Transport-level routing for the field lab. Helper names use the "mfd" prefix
// to avoid clashes with other test files of package main.

func mfdDrain(t *testing.T, sim simulator.LabSimulator) []any {
	t.Helper()
	d, ok := sim.(eventDrainer)
	if !ok {
		t.Fatalf("field simulator must implement eventDrainer")
	}
	return d.DrainEvents()
}

func TestDispatchMessageCommandNameFallbacks(t *testing.T) {
	for _, key := range []string{"type", "action", "event", "cmd"} {
		sim := simulator.NewFieldSimulator()
		raw := json.RawMessage(`{"` + key + `":"CMD_MEASURE"}`)
		if reply := dispatchMessage(sim, raw); reply != nil {
			t.Fatalf("%s: unexpected reply %+v", key, reply)
		}
		evs := mfdDrain(t, sim)
		if len(evs) != 1 {
			t.Fatalf("%s: want 1 MEASUREMENT event, got %d", key, len(evs))
		}
		if m, ok := evs[0].(simulator.FieldMeasurement); !ok || m.Type != "MEASUREMENT" {
			t.Fatalf("%s: unexpected event %#v", key, evs[0])
		}
	}
}

func TestDispatchMessageTypeWinsOverFallbacks(t *testing.T) {
	sim := simulator.NewFieldSimulator()
	raw := json.RawMessage(`{"type":"CMD_MEASURE","action":"CMD_DANCE"}`)
	if reply := dispatchMessage(sim, raw); reply != nil {
		t.Fatalf("unexpected reply %+v", reply)
	}
	if evs := mfdDrain(t, sim); len(evs) != 1 {
		t.Fatalf("want 1 event, got %d", len(evs))
	}
}

func TestDispatchMessageTransportErrors(t *testing.T) {
	sim := simulator.NewFieldSimulator()

	if r := dispatchMessage(sim, json.RawMessage(`{"fieldOe":5}`)); r == nil || r.Code != errMissingType || r.Type != "ERROR" {
		t.Fatalf("missing type: %+v", r)
	}
	if r := dispatchMessage(sim, json.RawMessage(`not json`)); r == nil || r.Code != errBadMessage {
		t.Fatalf("bad json: %+v", r)
	}
	if r := dispatchMessage(sim, json.RawMessage(`{"type":42}`)); r == nil || r.Code != errBadMessage {
		t.Fatalf("non-string type: %+v", r)
	}
	if evs := mfdDrain(t, sim); len(evs) != 0 {
		t.Fatalf("transport errors must not reach the simulator: %#v", evs)
	}
}

func TestDispatchMessageSimulatorErrorsComeThroughDrainEvents(t *testing.T) {
	sim := simulator.NewFieldSimulator()
	if r := dispatchMessage(sim, json.RawMessage(`{"type":"CMD_NOPE"}`)); r != nil {
		t.Fatalf("simulator-level errors are events, not transport replies: %+v", r)
	}
	evs := mfdDrain(t, sim)
	if len(evs) != 1 {
		t.Fatalf("want 1 event, got %d", len(evs))
	}
	if e, ok := evs[0].(simulator.FieldError); !ok || e.Code != simulator.FieldErrUnknownCommand || e.Cmd != "NOPE" {
		t.Fatalf("unexpected event %#v", evs[0])
	}
}

type mfdPanicSim struct{ simulator.LabSimulator }

func (mfdPanicSim) HandleMessage(string, json.RawMessage) { panic("boom") }

func TestDispatchMessageRecoversFromPanic(t *testing.T) {
	r := dispatchMessage(mfdPanicSim{}, json.RawMessage(`{"type":"CMD_X"}`))
	if r == nil || r.Code != errInternal || r.Cmd != "CMD_X" {
		t.Fatalf("panic not converted to an INTERNAL reply: %+v", r)
	}
}

func TestDrainInboundCountsHandledMessages(t *testing.T) {
	ch := make(chan json.RawMessage, inboundQueueSize)
	for i := 0; i < 3; i++ {
		ch <- json.RawMessage(`{}`)
	}
	n := 0
	if got := drainInbound(ch, func(json.RawMessage) { n++ }); got != 3 || n != 3 {
		t.Fatalf("drained %d, handled %d", got, n)
	}
	if got := drainInbound(ch, func(json.RawMessage) { n++ }); got != 0 {
		t.Fatalf("empty queue drained %d", got)
	}
}
