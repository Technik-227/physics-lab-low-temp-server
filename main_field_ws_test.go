package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// End-to-end tests of /ws/field over a real WebSocket. Helper names use the
// "mfw" prefix to avoid clashes with other test files of package main.

const mfwTimeout = 5 * time.Second

func mfwDial(t *testing.T, srv *httptest.Server) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/field"
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func mfwSend(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	if s, ok := v.(string); ok { // raw text frame, may be invalid JSON on purpose
		if err := conn.WriteMessage(websocket.TextMessage, []byte(s)); err != nil {
			t.Fatalf("write: %v", err)
		}
		return
	}
	if err := conn.WriteJSON(v); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// mfwUntil reads messages until pick returns true for one of them.
func mfwUntil(t *testing.T, conn *websocket.Conn, what string, pick func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(mfwTimeout)
	for {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for %s: %v", what, err)
		}
		var msg map[string]any
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("server sent invalid JSON %q: %v", data, err)
		}
		if pick(msg) {
			return msg
		}
	}
}

func mfwIsFrame(m map[string]any) bool { _, ok := m["phase"].(string); return ok }

func TestFieldWebSocketLoadsOneCurvePerAngle(t *testing.T) {
	srv := httptest.NewServer(newMux())
	defer srv.Close()
	conn := mfwDial(t, srv)

	mfwSend(t, conn, map[string]any{
		"type": "CMD_LOAD_CURVE", "fieldOe": 15000, "anglesDeg": []float64{0, 45, 90},
		"fromK": 93, "toK": 88, "stepK": 0.5,
	})

	// 11 temperature points per angle, angle by angle.
	series := map[float64][]float64{}
	n := 0
	for n < 33 {
		m := mfwUntil(t, conn, "MEASUREMENT", func(m map[string]any) bool { return m["type"] == "MEASUREMENT" })
		if m["source"] != "curve" || m["fieldOe"].(float64) != 15000 {
			t.Fatalf("unexpected measurement %#v", m)
		}
		a := m["angleDeg"].(float64)
		series[a] = append(series[a], m["resistivityuOhmCm"].(float64))
		n++
	}
	if len(series) != 3 {
		t.Fatalf("want 3 distinct angles, got %v", series)
	}
	for _, a := range []float64{0, 45, 90} {
		if len(series[a]) != 11 {
			t.Fatalf("angle %v: %d points, want 11", a, len(series[a]))
		}
	}
	// The transition lies inside 88..93 K, so the alpha curves must really differ.
	differs := func(x, y []float64) bool {
		for i := range x {
			if x[i] != y[i] {
				return true
			}
		}
		return false
	}
	if !differs(series[0], series[45]) || !differs(series[45], series[90]) || !differs(series[0], series[90]) {
		t.Fatalf("curves for different angles are identical: %v", series)
	}

	// Loading curves must not touch the live conditions the 3D scene shows.
	f := mfwUntil(t, conn, "frame", mfwIsFrame)
	if f["fieldOe"].(float64) != 0 || f["angleDeg"].(float64) != 0 || f["phase"] != "IDLE" {
		t.Fatalf("LOAD_CURVE changed the live state: %#v", f)
	}
}

func TestFieldWebSocketConditionsMeasurementsAndErrors(t *testing.T) {
	srv := httptest.NewServer(newMux())
	defer srv.Close()
	conn := mfwDial(t, srv)

	// Conditions, with and without the CMD_ prefix, and a nested payload.
	mfwSend(t, conn, map[string]any{"type": "CMD_SET_MAGNETIC_FIELD", "fieldOe": 99999}) // clamps to 15 kOe
	mfwSend(t, conn, map[string]any{"type": "set_angle", "payload": map[string]any{"angleDeg": 45}})
	mfwSend(t, conn, map[string]any{"type": "CMD_SET_TEMPERATURE", "targetTK": 92.0303})
	f := mfwUntil(t, conn, "frame with the new conditions", func(m map[string]any) bool {
		return mfwIsFrame(m) && m["fieldOe"] == 15000.0 && m["angleDeg"] == 45.0 && m["temperatureK"] == 92.0303
	})
	if f["phase"] != "MANUAL" {
		t.Fatalf("phase = %v, want MANUAL", f["phase"])
	}

	mfwSend(t, conn, map[string]any{"type": "CMD_MEASURE"})
	m := mfwUntil(t, conn, "MEASUREMENT", func(m map[string]any) bool { return m["type"] == "MEASUREMENT" })
	if m["angleDeg"] != 45.0 || m["fieldOe"] != 15000.0 || m["source"] != "manual" {
		t.Fatalf("measurement lost its (H, alpha): %#v", m)
	}

	// Transport errors reach the client instead of vanishing.
	mfwSend(t, conn, "this is not json")
	e := mfwUntil(t, conn, "BAD_MESSAGE", func(m map[string]any) bool { return m["type"] == "ERROR" })
	if e["code"] != errBadMessage {
		t.Fatalf("code = %v, want %s", e["code"], errBadMessage)
	}
	mfwSend(t, conn, map[string]any{"type": "CMD_DANCE"})
	e = mfwUntil(t, conn, "UNKNOWN_COMMAND", func(m map[string]any) bool { return m["type"] == "ERROR" })
	if e["code"] != "UNKNOWN_COMMAND" || e["cmd"] != "DANCE" {
		t.Fatalf("unexpected error %#v", e)
	}

	// Conditions are frozen during a sweep and the client is told so.
	mfwSend(t, conn, map[string]any{"type": "CMD_START_SWEEP", "fromK": 93, "toK": 88, "rateKmin": 1, "fieldOe": 15000, "angleDeg": 30})
	first := mfwUntil(t, conn, "first sweep point", func(m map[string]any) bool { return m["type"] == "MEASUREMENT" })
	if first["source"] != "sweep" || first["angleDeg"] != 30.0 || first["temperatureK"] != 93.0 {
		t.Fatalf("sweep did not start at the requested conditions: %#v", first)
	}
	mfwSend(t, conn, map[string]any{"type": "CMD_SET_ANGLE", "angleDeg": 10})
	e = mfwUntil(t, conn, "BUSY_SWEEPING", func(m map[string]any) bool { return m["type"] == "ERROR" })
	if e["code"] != "BUSY_SWEEPING" || e["cmd"] != "SET_ANGLE" {
		t.Fatalf("unexpected error %#v", e)
	}

	mfwSend(t, conn, map[string]any{"type": "CMD_STOP"})
	mfwUntil(t, conn, "IDLE frame", func(m map[string]any) bool { return mfwIsFrame(m) && m["phase"] == "IDLE" })
	mfwSend(t, conn, map[string]any{"type": "CMD_SET_ANGLE", "angleDeg": 10})
	mfwUntil(t, conn, "angle 10 frame", func(m map[string]any) bool { return mfwIsFrame(m) && m["angleDeg"] == 10.0 })
}

// A reconnect lands on a brand-new simulator: the server keeps no state between
// connections, so the client has to restore the conditions itself.
func TestFieldWebSocketEachConnectionHasItsOwnSimulator(t *testing.T) {
	srv := httptest.NewServer(newMux())
	defer srv.Close()

	c1 := mfwDial(t, srv)
	mfwSend(t, c1, map[string]any{"type": "CMD_SET_FIELD", "fieldOe": 15000, "angleDeg": 60})
	mfwUntil(t, c1, "conditions on connection 1", func(m map[string]any) bool {
		return mfwIsFrame(m) && m["fieldOe"] == 15000.0 && m["angleDeg"] == 60.0
	})
	_ = c1.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	c1.Close()

	c2 := mfwDial(t, srv)
	f := mfwUntil(t, c2, "first frame", mfwIsFrame)
	if f["fieldOe"] != 0.0 || f["angleDeg"] != 0.0 || f["phase"] != "IDLE" {
		t.Fatalf("new connection must start from a fresh simulator, got %#v", f)
	}
}
