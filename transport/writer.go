package transport

import (
	"strconv"
	"sync/atomic"
	"time"

	"physics-lab-server/wire"
)

const (
	TextMessage   = 1
	BinaryMessage = 2
)

type Conn interface {
	WriteMessage(messageType int, data []byte) error
	SetWriteDeadline(t time.Time) error
	EnableWriteCompression(enable bool)
}

type Format int

const (
	FormatJSON Format = iota
	FormatBinary
)

func (f Format) String() string {
	if f == FormatBinary {
		return wire.FormatBinary
	}
	return wire.FormatJSON
}

type Config struct {
	Codec            *wire.Codec
	WriteWait        time.Duration
	CompressMinBytes int
	IdleFrameDiv     int
	ChunkRows        int
	ExactJSON        bool
	RetainBuf        int
}

func DefaultConfig() Config {
	return Config{
		Codec:            wire.Default,
		WriteWait:        10 * time.Second,
		CompressMinBytes: 1024,
		IdleFrameDiv:     6,
		ChunkRows:        512,
		RetainBuf:        256 << 10,
	}
}

func ConfigFromEnv(get func(string) string) Config {
	c := DefaultConfig()
	num := func(key string, dst *int, min int) {
		if s := get(key); s != "" {
			if n, err := strconv.Atoi(s); err == nil && n >= min {
				*dst = n
			}
		}
	}
	num("WS_COMPRESS_MIN_BYTES", &c.CompressMinBytes, 0)
	num("IDLE_FRAME_DIV", &c.IdleFrameDiv, 1)
	num("BATCH_CHUNK_ROWS", &c.ChunkRows, 1)
	if s := get("JSON_SIG_DIGITS"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 && n <= 17 {
			if n == 0 {
				c.ExactJSON = true
			} else {
				p := wire.DefaultPolicy()
				p.JSONSig = n
				c.Codec = wire.NewCodec(p)
			}
		}
	}
	return c
}

var Totals struct {
	Messages, Bytes, Dropped, Fallbacks, Batches, BatchedRows atomic.Int64
	BinaryConns, JSONConns                                    atomic.Int64
}

type Writer struct {
	conn Conn
	fmt  Format
	cfg  Config
	enc  *wire.Encoder
	buf  []byte
	idle int
}

func NewWriter(conn Conn, f Format, cfg Config) *Writer {
	if cfg.Codec == nil {
		cfg.Codec = wire.Default
	}
	if cfg.ChunkRows < 1 {
		cfg.ChunkRows = 512
	}
	if cfg.IdleFrameDiv < 1 {
		cfg.IdleFrameDiv = 1
	}
	if cfg.RetainBuf < 4096 {
		cfg.RetainBuf = 4096
	}
	w := &Writer{conn: conn, fmt: f, cfg: cfg}
	if f == FormatBinary {
		w.enc = cfg.Codec.NewEncoder()
		Totals.BinaryConns.Add(1)
	} else {
		Totals.JSONConns.Add(1)
	}
	return w
}

func (w *Writer) Format() Format { return w.fmt }

func (w *Writer) Send(v any) error {
	if w.fmt == FormatBinary {
		if w.cfg.IdleFrameDiv > 1 && w.enc.IsIdleFrame(v) {
			skip := w.idle%w.cfg.IdleFrameDiv != 0
			w.idle++
			if skip {
				Totals.Dropped.Add(1)
				return nil
			}
		} else {
			w.idle = 0
		}
		buf, err := w.enc.Append(w.buf[:0], v)
		if err == nil {
			return w.flush(BinaryMessage, buf)
		}
		Totals.Fallbacks.Add(1)
	}
	return w.sendJSON(v)
}

func (w *Writer) sendJSON(v any) error {
	var (
		buf []byte
		err error
	)
	if w.cfg.ExactJSON {
		buf, err = wire.AppendStdJSON(w.buf[:0], v)
	} else {
		buf, err = w.cfg.Codec.AppendJSON(w.buf[:0], v)
	}
	if err != nil {
		return err
	}
	return w.flush(TextMessage, buf)
}

func (w *Writer) SendEvents(evts []any) error {
	if w.fmt != FormatBinary {
		for _, e := range evts {
			if err := w.sendJSON(e); err != nil {
				return err
			}
		}
		return nil
	}
	for i := 0; i < len(evts); {
		j := i + 1
		if w.enc.Batchable(evts[i]) {
			for j < len(evts) && sameType(evts[i], evts[j]) {
				j++
			}
		}
		if j-i >= 2 {
			if err := w.sendBatch(evts[i:j]); err != nil {
				return err
			}
		} else if err := w.Send(evts[i]); err != nil {
			return err
		}
		i = j
	}
	return nil
}

func (w *Writer) sendBatch(rows []any) error {
	parts := (len(rows) + w.cfg.ChunkRows - 1) / w.cfg.ChunkRows
	for p := 0; p < parts; p++ {
		lo := p * w.cfg.ChunkRows
		hi := min(lo+w.cfg.ChunkRows, len(rows))
		buf, err := w.enc.AppendBatch(w.buf[:0], rows[lo:hi], p, parts)
		if err != nil {
			Totals.Fallbacks.Add(1)
			for _, r := range rows[lo:] {
				if err := w.sendJSON(r); err != nil {
					return err
				}
			}
			return nil
		}
		Totals.Batches.Add(1)
		Totals.BatchedRows.Add(int64(hi - lo))
		if err := w.flush(BinaryMessage, buf); err != nil {
			return err
		}
	}
	return nil
}

func (w *Writer) flush(typ int, data []byte) error {
	_ = w.conn.SetWriteDeadline(time.Now().Add(w.cfg.WriteWait))
	w.conn.EnableWriteCompression(w.cfg.CompressMinBytes > 0 && len(data) >= w.cfg.CompressMinBytes)
	err := w.conn.WriteMessage(typ, data)
	Totals.Messages.Add(1)
	Totals.Bytes.Add(int64(len(data)))
	if cap(data) <= w.cfg.RetainBuf {
		w.buf = data[:0]
	} else {
		w.buf = nil
	}
	return err
}
