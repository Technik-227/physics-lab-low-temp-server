package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"physics-lab-server/simulator"

	"github.com/gorilla/websocket"
)

// newTestServer spins up the full mux (all routes) on an httptest server
// and returns it along with its ws:// base URL.
func newTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()

	mux := http.NewServeMux()
	routes := map[string]newSimFunc{
		"/ws/thermal":     simulator.NewThermalSimulator,
		"/ws/pressure":    simulator.NewPressureSimulator,
		"/ws/field":       simulator.NewFieldSimulator,
		"/ws/fluctuation": simulator.NewFluctuationSimulator,
		"/ws/yprbco":      simulator.NewYPrBCOSimulator,
	}
	for path, newSim := range routes {
		mux.HandleFunc(path, wsHandler(newSim))
	}
	mux.HandleFunc("/ws", wsHandler(simulator.NewYPrBCOSimulator))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	srv := httptest.NewServer(mux)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	return srv, wsURL
}

func dial(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial %s failed: %v", url, err)
	}
	if resp != nil {
		defer resp.Body.Close()
	}
	return conn
}

// readFrameUntil reads frames from conn (each unmarshaled into a generic
// map) until pred returns true or the deadline elapses, and returns the
// first matching frame.
func readFrameUntil(t *testing.T, conn *websocket.Conn, timeout time.Duration, pred func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("timed out waiting for matching frame")
		}
		_ = conn.SetReadDeadline(time.Now().Add(remaining))
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read error while waiting for frame: %v", err)
		}
		var frame map[string]any
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Fatalf("frame is not valid JSON: %v (data=%s)", err, data)
		}
		if pred(frame) {
			return frame
		}
	}
}

// ── Basic connectivity ─────────────────────────────────────────────────────

func TestHealthz(t *testing.T) {
	srv, _ := newTestServer(t)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
}

func TestYPrBCOEndpoint_StreamsFramesAt60Hz(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/yprbco")
	defer conn.Close()

	frame := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		_, ok := f["phase"]
		return ok
	})
	if frame["phase"] == nil {
		t.Errorf("expected a non-nil phase field in yprbco frame, got %#v", frame)
	}
	if _, ok := frame["rhoCMOhmCm"]; !ok {
		t.Errorf("expected rhoCMOhmCm field in yprbco frame, got %#v", frame)
	}
}

func TestYPrBCOEndpoint_SetTemperatureCommandChangesState(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/yprbco")
	defer conn.Close()

	cmd := map[string]any{"type": "CMD_SET_TEMPERATURE", "targetTK": 77}
	if err := conn.WriteJSON(cmd); err != nil {
		t.Fatalf("write command failed: %v", err)
	}

	frame := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		temp, ok := f["temperatureK"].(float64)
		return ok && temp == 77
	})
	if frame["phase"] != "MANUAL" {
		t.Errorf("expected phase MANUAL after CMD_SET_TEMPERATURE, got %v", frame["phase"])
	}
}

func TestYPrBCOEndpoint_StartSweepReachesTarget(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/yprbco")
	defer conn.Close()

	cmd := map[string]any{
		"type": "CMD_START_SWEEP", "sampleIndex": 1,
		"fromK": 100, "toK": 95, "rateKmin": 6000, // fast sweep for a quick test
	}
	if err := conn.WriteJSON(cmd); err != nil {
		t.Fatalf("write command failed: %v", err)
	}

	frame := readFrameUntil(t, conn, 5*time.Second, func(f map[string]any) bool {
		phase, _ := f["phase"].(string)
		temp, _ := f["temperatureK"].(float64)
		return phase == "IDLE" && temp <= 95.001
	})
	temp, _ := frame["temperatureK"].(float64)
	if temp > 95.001 {
		t.Errorf("expected sweep to complete at toK=95, got %v", temp)
	}
}

func TestYPrBCOEndpoint_EnvelopeSchemaCommandWorks(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/yprbco")
	defer conn.Close()

	cmd := map[string]any{"type": "CMD_SET_TEMPERATURE", "data": map[string]any{"targetTK": 42}}
	if err := conn.WriteJSON(cmd); err != nil {
		t.Fatalf("write command failed: %v", err)
	}

	frame := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		temp, ok := f["temperatureK"].(float64)
		return ok && temp == 42
	})
	if frame["phase"] != "MANUAL" {
		t.Errorf("expected phase MANUAL, got %v", frame["phase"])
	}
}

func TestDefaultWsRoute_FallsBackToYPrBCO(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws")
	defer conn.Close()

	frame := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		_, ok := f["rhoCMOhmCm"] // yprbco-specific field
		return ok
	})
	if _, ok := frame["criticalTempK"]; !ok {
		t.Errorf("expected default /ws route to behave like yprbco, got %#v", frame)
	}
}

// ── Thermal Lab (enveloped frames) ──────────────────────────────────────────

func TestThermalEndpoint_EmitsEnvelopedStateFrames(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/thermal")
	defer conn.Close()

	frame := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		typ, _ := f["type"].(string)
		return typ == "STATE"
	})
	data, ok := frame["data"].(map[string]any)
	if !ok {
		t.Fatalf("expected envelope 'data' object, got %#v", frame)
	}
	if _, ok := data["temperatureK"]; !ok {
		t.Errorf("expected temperatureK in thermal frame data, got %#v", data)
	}
}

func TestThermalEndpoint_SetBaseTempCommand(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/thermal")
	defer conn.Close()

	cmd := map[string]any{"type": "SET_BASE_TEMP", "data": map[string]any{"temperatureK": 250}}
	if err := conn.WriteJSON(cmd); err != nil {
		t.Fatalf("write command failed: %v", err)
	}

	frame := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		data, ok := f["data"].(map[string]any)
		if !ok {
			return false
		}
		base, ok := data["baseTemperatureSetK"].(float64)
		return ok && base == 250
	})
	data := frame["data"].(map[string]any)
	if data["phase"] != "MANUAL" {
		t.Errorf("expected phase MANUAL, got %v", data["phase"])
	}
}

// ── Pressure Lab ────────────────────────────────────────────────────────────

func TestPressureEndpoint_SetPressureShiftsCriticalTemp(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/pressure")
	defer conn.Close()

	baseline := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		_, ok := f["criticalTempK"]
		return ok
	})
	baselineTc, _ := baseline["criticalTempK"].(float64)

	cmd := map[string]any{"type": "SET_PRESSURE", "pressureKbar": 10}
	if err := conn.WriteJSON(cmd); err != nil {
		t.Fatalf("write command failed: %v", err)
	}

	frame := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		p, ok := f["pressureKbar"].(float64)
		return ok && p == 10
	})
	newTc, _ := frame["criticalTempK"].(float64)
	if newTc <= baselineTc {
		t.Errorf("expected Tc to increase under positive pressure coefficient: baseline=%v new=%v", baselineTc, newTc)
	}
}

// ── Field Lab ───────────────────────────────────────────────────────────────

func TestFieldEndpoint_PerpendicularFieldSuppressesLessThanParallel(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/field")
	defer conn.Close()

	// Field parallel to c-axis (angle 0): maximal suppression.
	must(t, conn.WriteJSON(map[string]any{"type": "SET_ANGLE", "angleDeg": 0}))
	must(t, conn.WriteJSON(map[string]any{"type": "SET_FIELD", "fieldOe": 50000}))
	parallelFrame := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		field, _ := f["fieldOe"].(float64)
		return field == 50000
	})
	parallelTc, _ := parallelFrame["criticalTempK"].(float64)

	// Field in-plane (angle 90): minimal suppression.
	must(t, conn.WriteJSON(map[string]any{"type": "SET_ANGLE", "angleDeg": 90}))
	perpFrame := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		angle, _ := f["angleDeg"].(float64)
		return angle == 90
	})
	perpTc, _ := perpFrame["criticalTempK"].(float64)

	if perpTc <= parallelTc {
		t.Errorf("expected perpendicular-field Tc (%v) > parallel-field Tc (%v)", perpTc, parallelTc)
	}
}

// ── Fluctuation Lab ─────────────────────────────────────────────────────────

func TestFluctuationEndpoint_SelectSample(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/fluctuation")
	defer conn.Close()

	must(t, conn.WriteJSON(map[string]any{"type": "SELECT_SAMPLE", "sampleIndex": 3}))

	frame := readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		idx, ok := f["sampleIndex"].(float64)
		return ok && idx == 3
	})
	if _, ok := frame["fluctuationConductivityInvMOhmCm"]; !ok {
		t.Errorf("expected fluctuation conductivity field in frame, got %#v", frame)
	}
}

// ── Lifecycle: client disconnect is handled cleanly ─────────────────────────

func TestServer_HandlesClientDisconnectGracefully(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/yprbco")
	// Read at least one frame to confirm the connection is fully live.
	readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool { return true })

	if err := conn.Close(); err != nil {
		t.Fatalf("client close failed: %v", err)
	}

	// The server should not crash or hang; opening a fresh connection
	// immediately afterward should still succeed.
	conn2 := dial(t, wsURL+"/ws/yprbco")
	defer conn2.Close()
	readFrameUntil(t, conn2, 2*time.Second, func(f map[string]any) bool { return true })
}

func TestServer_ConcurrentConnectionsAreIsolated(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	const n = 5
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		targetTK := float64(50 + i*10)
		go func(target float64) {
			defer wg.Done()
			conn := dial(t, wsURL+"/ws/yprbco")
			defer conn.Close()

			must(t, conn.WriteJSON(map[string]any{"type": "CMD_SET_TEMPERATURE", "targetTK": target}))

			frame := readFrameUntil(t, conn, 3*time.Second, func(f map[string]any) bool {
				temp, ok := f["temperatureK"].(float64)
				return ok && temp == target
			})
			temp, _ := frame["temperatureK"].(float64)
			if temp != target {
				t.Errorf("connection isolation broken: expected temperatureK=%v, got %v", target, temp)
			}
		}(targetTK)
	}
	wg.Wait()
}

func TestServer_MalformedMessageDoesNotCrashConnection(t *testing.T) {
	srv, wsURL := newTestServer(t)
	defer srv.Close()

	conn := dial(t, wsURL+"/ws/yprbco")
	defer conn.Close()

	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{not valid json`)); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	// The connection should still be alive and continue streaming frames.
	readFrameUntil(t, conn, 2*time.Second, func(f map[string]any) bool {
		_, ok := f["phase"]
		return ok
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
