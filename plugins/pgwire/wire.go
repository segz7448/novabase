package pgwire

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
)

// message builds one backend message.
type message struct{ b []byte }

func newMessage(kind byte) *message { return &message{b: []byte{kind, 0, 0, 0, 0}} }

func (m *message) int16(v int) *message {
	m.b = binary.BigEndian.AppendUint16(m.b, uint16(v))
	return m
}
func (m *message) int32(v int) *message {
	m.b = binary.BigEndian.AppendUint32(m.b, uint32(v))
	return m
}
func (m *message) bytes(v []byte) *message { m.b = append(m.b, v...); return m }
func (m *message) str(v string) *message {
	for i := 0; i < len(v); i++ {
		if v[i] == 0 {
			v = v[:i]
			break
		}
	}
	m.b = append(append(m.b, v...), 0)
	return m
}
func (m *message) send(w *bufio.Writer) {
	binary.BigEndian.PutUint32(m.b[1:5], uint32(len(m.b)-1))
	_, _ = w.Write(m.b) // a failed write surfaces on Flush
}

var errMalformed = errors.New("malformed message")

// readBody reads a length-prefixed body, refusing anything above limit.
func readBody(r io.Reader, limit int) ([]byte, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint32(size[:])) - 4
	if n < 0 || n > limit {
		return nil, errMalformed
	}
	body := make([]byte, n)
	_, err := io.ReadFull(r, body)
	return body, err
}

// reader walks a frontend message body. bad stays set after any short read.
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) take(n int) []byte {
	if r.bad || n < 0 || n > len(r.b) {
		r.bad = true
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}
func (r *reader) int16() int {
	if v := r.take(2); v != nil {
		return int(binary.BigEndian.Uint16(v))
	}
	return 0
}
func (r *reader) int32() int {
	if v := r.take(4); v != nil {
		return int(int32(binary.BigEndian.Uint32(v)))
	}
	return 0
}
func (r *reader) str() string {
	for i, c := range r.b {
		if c == 0 {
			v := string(r.b[:i])
			r.b = r.b[i+1:]
			return v
		}
	}
	r.bad = true
	return ""
}
