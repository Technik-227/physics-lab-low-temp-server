package wire

import (
	"encoding/binary"
	"errors"
	"io"
)

func WriteRecord(w io.Writer, payload []byte) error {
	var hdr [8]byte
	binary.LittleEndian.PutUint32(hdr[:4], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := w.Write(payload); err != nil {
		return err
	}
	if pad := (8 - len(payload)%8) % 8; pad > 0 {
		var z [8]byte
		_, err := w.Write(z[:pad])
		return err
	}
	return nil
}

func SplitRecords(body []byte) ([][]byte, error) {
	var out [][]byte
	for off := 0; off < len(body); {
		if off+8 > len(body) {
			return nil, errShort
		}
		n := int(binary.LittleEndian.Uint32(body[off:]))
		off += 8
		if n < 0 || off+n > len(body) {
			return nil, errors.New("wire: record exceeds body")
		}
		out = append(out, body[off:off+n])
		off += n + (8-n%8)%8
	}
	return out, nil
}
