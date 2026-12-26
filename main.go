package main

import (
	"compress/flate"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"physics-lab-server/simulator"
	"physics-lab-server/transport"
	"physics-lab-server/wire"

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

// ALLOWED_ORIGINS is a comma separated list of browser origins that may open a
// WebSocket, e.g. "https://lab.example.com,http://localhost:5173". "*" or an
// empty value allows every origin (development default). Requests without an
// Origin header (curl, native clients) and same-origin requests always pass.
const envAllowedOrigins = "ALLOWED_ORIGINS"

// Wire configuration (see docs/WIRE_PROTOCOL.md). WS_COMPRESSION=off disables
// permessage-deflate negotiation altogether; the other knobs are read by
// transport.ConfigFromEnv (WS_COMPRESS_MIN_BYTES, IDLE_FRAME_DIV,
// BATCH_CHUNK_ROWS, JSON_SIG_DIGITS).
var (
	allowedOrigins = parseOrigins(os.Getenv(envAllowedOrigins))
	txConfig       = transport.ConfigFromEnv(os.Getenv)
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin:     checkOrigin(allowedOrigins),
	// physlab.v2 is opt-in: a client that does not offer it gets the legacy
	// JSON text protocol, byte-for-byte compatible with older frontends.
	Subprotocols:      []string{wire.Subprotocol},
	EnableCompression: !strings.EqualFold(os.Getenv("WS_COMPRESSION"), "off"),
}

func parseOrigins(csv string) []string {
	var out []string
	for _, o := range strings.Split(csv, ",") {
		o = strings.TrimRight(strings.TrimSpace(o), "/")
		if o != "" {
			out = append(out, strings.ToLower(o))
		}
	}
	return out
}

// originAllowed is the single origin policy shared by the WebSocket upgrade and
// the HTTP (CORS) endpoints.
func originAllowed(allowed []string) func(origin, host string) bool {
	allowAll := len(allowed) == 0
	for _, a := range allowed {
		if a == "*" {
			allowAll = true
		}
	}
	return func(origin, host string) bool {
		if allowAll || origin == "" {
			return true
		}
		if u, err := url.Parse(origin); err == nil && strings.EqualFold(u.Host, host) {
			return true // same origin
		}
		o := strings.ToLower(strings.TrimRight(origin, "/"))
		for _, a := range allowed {
			if a == o {
				return true
			}
		}
		return false
	}
}

func checkOrigin(allowed []string) func(*http.Request) bool {
	ok := originAllowed(allowed)
	return func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if ok(origin, r.Host) {
			return true
		}
		log.Printf("rejecting websocket from origin %q (allowed: %v)", origin, allowed)
		return false
	}
}

// serverError is the generic "your message was not understood" reply sent by
// the transport layer. Lab simulators may emit their own ERROR events with the
// same shape (see simulator.FieldError).
type serverError struct {
	Type    string `json:"type"` // always "ERROR"
	Code    string `json:"code"`
	Message string `json:"message"`
	Cmd     string `json:"cmd,omitempty"` // command name as received, when known
}

const (
	errBadMessage  = "BAD_MESSAGE"
	errMissingType = "MISSING_TYPE"
	errInternal    = "INTERNAL"
)

type newSimFunc func() simulator.LabSimulator

type eventDrainer interface {
	DrainEvents() []any
}

type commandFlusher interface {
	FlushCommands() (any, bool)
}

var _ simulator.LabSimulator = (*simulator.SchubnikovSimulator)(nil)

// Lab No 4 (/ws/field): streams MEASUREMENT events through DrainEvents.
var (
	_ simulator.LabSimulator = (*simulator.FieldSimulator)(nil)
	_ eventDrainer           = (*simulator.FieldSimulator)(nil)
)

var (
	_ simulator.LabSimulator = (*simulator.ThermalSimulator)(nil)
	_ eventDrainer           = (*simulator.ThermalSimulator)(nil)
	_ commandFlusher         = (*simulator.ThermalSimulator)(nil)
)

func newSchubnikov() simulator.LabSimulator { return simulator.NewSchubnikovSimulator() }

var routes = map[string]newSimFunc{
	"/ws/thermal":     simulator.NewThermalSimulator,
	"/ws/pressure":    simulator.NewPressureSimulator,
	"/ws/field":       simulator.NewFieldSimulator,
	"/ws/fluctuation": simulator.NewFluctuationSimulator,
	"/ws/yprbco":      simulator.NewYPrBCOSimulator,
	"/ws/schubnikov":  newSchubnikov,
}

func newMux() *http.ServeMux {
	mux := http.NewServeMux()
	for path, newSim := range routes {
		mux.HandleFunc(path, wsHandler(newSim))
	}
	mux.HandleFunc("/ws", wsHandler(simulator.NewYPrBCOSimulator))

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	// Static reference datasets (field / thermal / schubnikov curves): served
	// once, compressed and cacheable, instead of inside WebSocket transactions.
	mux.Handle(transport.CurvePath, transport.WithCORS(originAllowed(allowedOrigins), transport.CurveHandler()))

	// Process-wide wire counters (messages, bytes, decimated idle frames, ...).
	mux.HandleFunc("/statsz", func(w http.ResponseWriter, r *http.Request) {
		t := &transport.Totals
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]int64{
			"messages": t.Messages.Load(), "bytes": t.Bytes.Load(),
			"idleFramesDropped": t.Dropped.Load(), "jsonFallbacks": t.Fallbacks.Load(),
			"batches": t.Batches.Load(), "batchedRows": t.BatchedRows.Load(),
			"binaryConns": t.BinaryConns.Load(), "jsonConns": t.JSONConns.Load(),
		})
	})
	return mux
}

func listenAddr() string {
	port := strings.TrimPrefix(strings.TrimSpace(os.Getenv("PORT")), ":")
	if port == "" {
		port = "8080"
	}
	return ":" + port
}

func main() {
	addr := listenAddr()
	port := strings.TrimPrefix(addr, ":")
	log.Printf("labs-server listening on %s", addr)
	for path := range routes {
		log.Printf("  ws://localhost:%s%s", port, path)
	}
	log.Printf("  ws://localhost:%s/ws (default -> yprbco)", port)
	log.Printf("field lab dataset: %s", simulator.FieldDatasetSummary())
	if o := os.Getenv(envAllowedOrigins); o == "" {
		log.Printf("%s not set: accepting WebSocket connections from any origin", envAllowedOrigins)
	} else {
		log.Printf("%s=%s", envAllowedOrigins, o)
	}
	log.Printf("wire: subprotocol %q (binary), legacy JSON otherwise; compression=%v min=%dB idleDiv=%d chunkRows=%d exactJSON=%v",
		wire.Subprotocol, upgrader.EnableCompression, txConfig.CompressMinBytes, txConfig.IdleFrameDiv, txConfig.ChunkRows, txConfig.ExactJSON)
	log.Printf("  http://localhost:%s%s{field|thermal|schubnikov}  (reference curves)", port, transport.CurvePath)

	srv := &http.Server{
		Addr:              addr,
		Handler:           newMux(),
		ReadHeaderTimeout: 10 * time.Second, // slow-loris guard; hijacked WS conns are unaffected
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("server error: %v", err)
	}
}

func wsHandler(newSim newSimFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		format, label := transport.FormatJSON, wire.FormatJSON
		for _, p := range websocket.Subprotocols(r) {
			if p == wire.Subprotocol {
				format, label = transport.FormatBinary, wire.FormatBinary
				break
			}
		}
		conn, err := upgrader.Upgrade(w, r, http.Header{wire.HeaderFormat: {label}})
		if err != nil {
			// Upgrade has already written the HTTP error response.
			log.Printf("upgrade error on %s from %s: %v", r.URL.Path, r.RemoteAddr, err)
			return
		}
		// Compression only ever applies to messages >= WS_COMPRESS_MIN_BYTES
		// (see transport.Writer); BestSpeed keeps the CPU cost of those small.
		_ = conn.SetCompressionLevel(flate.BestSpeed)
		log.Printf("ws open  %s from %s format=%s", r.URL.Path, r.RemoteAddr, label)
		defer log.Printf("ws close %s from %s", r.URL.Path, r.RemoteAddr)
		handleConnection(conn, newSim(), transport.NewWriter(conn, format, txConfig))
	}
}

func handleConnection(conn *websocket.Conn, sim simulator.LabSimulator, out *transport.Writer) {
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

	// replies collects transport-level errors produced while dispatching; they
	// are written by this goroutine only (gorilla allows a single writer).
	var replies []any
	dispatch := func(raw json.RawMessage) {
		if e := dispatchMessage(sim, raw); e != nil {
			replies = append(replies, e)
		}
	}
	flushReplies := func() error {
		for _, r := range replies {
			if err := out.Send(r); err != nil {
				return err
			}
		}
		replies = replies[:0]
		return nil
	}

	for {
		select {
		case raw := <-msgCh:
			dispatch(raw)
			drainInbound(msgCh, dispatch)

			if err := flushReplies(); err != nil {
				return
			}
			if err := flushCommands(out, sim); err != nil {
				return
			}
			if err := flushEvents(out, sim); err != nil {
				return
			}

		case <-ticker.C:
			// Commands picked up here (the select may prefer the ticker while
			// messages are queued) get the same flushing as in the branch above.
			dispatched := drainInbound(msgCh, dispatch)

			now := time.Now()
			dt := now.Sub(lastTick).Seconds()
			lastTick = now
			if dt <= 0 {
				dt = dtFrameS
			} else if dt > maxFrameDtS {
				dt = maxFrameDtS
			}

			if err := flushReplies(); err != nil {
				return
			}
			if dispatched > 0 {
				if err := flushCommands(out, sim); err != nil {
					return
				}
			}
			frame, send := sim.Tick(dt)
			if send {
				if err := out.Send(frame); err != nil {
					return
				}
			}
			if err := flushEvents(out, sim); err != nil {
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

// drainInbound dispatches every queued message (at most inboundQueueSize) and
// reports how many it handled.
func drainInbound(msgCh <-chan json.RawMessage, dispatch func(json.RawMessage)) int {
	n := 0
	for ; n < inboundQueueSize; n++ {
		select {
		case raw := <-msgCh:
			dispatch(raw)
		default:
			return n
		}
	}
	return n
}

func flushCommands(out *transport.Writer, sim simulator.LabSimulator) error {
	f, ok := sim.(commandFlusher)
	if !ok {
		return nil
	}
	if frame, send := f.FlushCommands(); send {
		return out.Send(frame)
	}
	return nil
}

// flushEvents hands the whole drained queue to the Writer, which coalesces
// runs of identical events into columnar batches for physlab.v2 clients and
// sends them one by one (as before) to legacy JSON clients.
func flushEvents(out *transport.Writer, sim simulator.LabSimulator) error {
	drainer, ok := sim.(eventDrainer)
	if !ok {
		return nil
	}
	evts := drainer.DrainEvents()
	if len(evts) == 0 {
		return nil
	}
	return out.SendEvents(evts)
}

// dispatchMessage routes one inbound frame to the simulator. The command name
// is taken from "type", falling back to "action", "event" or "cmd". It returns
// a non-nil *serverError when the frame itself could not be understood, so the
// client learns about it instead of the message vanishing silently.
func dispatchMessage(sim simulator.LabSimulator, raw json.RawMessage) (reply *serverError) {
	var msgType string
	defer func() {
		if r := recover(); r != nil {
			log.Printf("recovered from panic while handling message: %v", r)
			reply = &serverError{Type: "ERROR", Code: errInternal, Message: "internal error while handling message", Cmd: msgType}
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
		return &serverError{Type: "ERROR", Code: errBadMessage, Message: fmt.Sprintf("message is not a JSON object with a string command: %v", err)}
	}

	msgType = head.Type
	for _, alt := range []string{head.Action, head.Event, head.Cmd} {
		if msgType != "" {
			break
		}
		msgType = alt
	}
	if msgType == "" {
		return &serverError{Type: "ERROR", Code: errMissingType, Message: `message has none of "type", "action", "event", "cmd"`}
	}

	sim.HandleMessage(msgType, raw)
	return nil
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
