package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"time"

	"physics-lab-server/simulator"

	"github.com/gorilla/websocket"
)

const (
	frameHz  = 60
	dtFrameS = 1.0 / frameHz

	maxFrameDtS = 0.25

	writeWait        = 10 * time.Second
	pongWait         = 60 * time.Second
	pingPeriod       = (pongWait * 9) / 10
	maxMessageSize   = 16384
	inboundQueueSize = 128
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

type newSimFunc func() simulator.LabSimulator

type eventDrainer interface {
	DrainEvents() []any
}

type commandFlusher interface {
	FlushCommands() (any, bool)
}

var _ simulator.LabSimulator = (*simulator.SchubnikovSimulator)(nil)

// Compile-time checks: the thermal-conductivity simulator (Lab 2, lead) speaks the
// same optional extension protocol as the other labs.
var (
	_ simulator.LabSimulator = (*simulator.ThermalSimulator)(nil)
	_ eventDrainer           = (*simulator.ThermalSimulator)(nil)
	_ commandFlusher         = (*simulator.ThermalSimulator)(nil)
)

func newSchubnikov() simulator.LabSimulator { return simulator.NewSchubnikovSimulator() }

func main() {
	mux := http.NewServeMux()

	routes := map[string]newSimFunc{
		"/ws/thermal":     simulator.NewThermalSimulator, // Pb: lambda(T), normal vs superconducting
		"/ws/pressure":    simulator.NewPressureSimulator,
		"/ws/field":       simulator.NewFieldSimulator,
		"/ws/fluctuation": simulator.NewFluctuationSimulator,
		"/ws/yprbco":      simulator.NewYPrBCOSimulator,
		"/ws/schubnikov":  newSchubnikov,
	}
	for path, newSim := range routes {
		mux.HandleFunc(path, wsHandler(newSim))
	}

	mux.HandleFunc("/ws", wsHandler(simulator.NewYPrBCOSimulator))

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	addr := ":" + port
	log.Printf("labs-server listening on %s", addr)
	for path := range routes {
		log.Printf("  ws://localhost:%s%s", port, path)
	}
	log.Printf("  ws://localhost:%s/ws (default -> yprbco)", port)

	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("server error: %v", err)
	}
}

func wsHandler(newSim newSimFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Printf("upgrade error: %v", err)
			return
		}
		handleConnection(conn, newSim())
	}
}

func handleConnection(conn *websocket.Conn, sim simulator.LabSimulator) {
	defer conn.Close()

	conn.SetReadLimit(maxMessageSize)
	_ = conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(pongWait))
	})

	msgCh := make(chan json.RawMessage, inboundQueueSize)
	readErrCh := make(chan error, 1)
	done := make(chan struct{})
	defer close(done)
	go readPump(conn, msgCh, readErrCh, done)

	ticker := time.NewTicker(time.Second / frameHz)
	defer ticker.Stop()
	lastTick := time.Now()

	pinger := time.NewTicker(pingPeriod)
	defer pinger.Stop()

	for {
		select {
		case raw := <-msgCh:
			dispatchMessage(sim, raw)
			drainInbound(sim, msgCh)

			if err := flushCommands(conn, sim); err != nil {
				return
			}
			if err := flushEvents(conn, sim); err != nil {
				return
			}

		case <-ticker.C:
			drainInbound(sim, msgCh)

			now := time.Now()
			dt := now.Sub(lastTick).Seconds()
			lastTick = now
			if dt <= 0 {
				dt = dtFrameS
			} else if dt > maxFrameDtS {
				dt = maxFrameDtS
			}

			frame, send := sim.Tick(dt)
			if send {
				if err := writeJSON(conn, frame); err != nil {
					return
				}
			}
			if err := flushEvents(conn, sim); err != nil {
				return
			}

		case <-pinger.C:
			_ = conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}

		case err := <-readErrCh:
			if websocket.IsUnexpectedCloseError(err,
				websocket.CloseGoingAway,
				websocket.CloseNormalClosure,
				websocket.CloseNoStatusReceived,
			) {
				log.Printf("ws read error: %v", err)
			}
			return
		}
	}
}

func drainInbound(sim simulator.LabSimulator, msgCh <-chan json.RawMessage) {
	for i := 0; i < inboundQueueSize; i++ {
		select {
		case raw := <-msgCh:
			dispatchMessage(sim, raw)
		default:
			return
		}
	}
}

func flushCommands(conn *websocket.Conn, sim simulator.LabSimulator) error {
	f, ok := sim.(commandFlusher)
	if !ok {
		return nil
	}
	if frame, send := f.FlushCommands(); send {
		return writeJSON(conn, frame)
	}
	return nil
}

func flushEvents(conn *websocket.Conn, sim simulator.LabSimulator) error {
	drainer, ok := sim.(eventDrainer)
	if !ok {
		return nil
	}
	for _, evt := range drainer.DrainEvents() {
		if err := writeJSON(conn, evt); err != nil {
			return err
		}
	}
	return nil
}

func writeJSON(conn *websocket.Conn, v any) error {
	_ = conn.SetWriteDeadline(time.Now().Add(writeWait))
	return conn.WriteJSON(v)
}

func dispatchMessage(sim simulator.LabSimulator, raw json.RawMessage) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("recovered from panic while handling message: %v", r)
		}
	}()

	var head struct {
		Type   string `json:"type"`
		Action string `json:"action"`
		Event  string `json:"event"`
		Cmd    string `json:"cmd"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		log.Printf("dropping malformed inbound message: %v", err)
		return
	}

	msgType := head.Type
	for _, alt := range []string{head.Action, head.Event, head.Cmd} {
		if msgType != "" {
			break
		}
		msgType = alt
	}
	if msgType == "" {
		return
	}

	sim.HandleMessage(msgType, raw)
}

func readPump(conn *websocket.Conn, msgCh chan<- json.RawMessage, errCh chan<- error, done <-chan struct{}) {
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			select {
			case errCh <- err:
			default:
			}
			return
		}
		select {
		case msgCh <- data:
		case <-done:
			return
		default:
			log.Printf("inbound command queue full; dropping message")
		}
	}
}
