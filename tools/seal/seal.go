// Package seal encrypts a stream into a self-describing file.
//
// The algorithm and the key that protected a file are written in its header,
// so files made under an older choice stay readable after the owner picks
// another algorithm or rotates the key. Each file has its own random data key,
// wrapped by a Wrapper, and is cut into chunks that are authenticated one by
// one, so a changed, reordered or shortened file is refused.
//
// Format 1:
//
//	magic[8] | algorithm[1] | keyID length[1] | keyID |
//	wrapped length[2] | wrapped data key | chunk... | final chunk
//
// A chunk is up to 64 KiB of plaintext followed by its tag. Its nonce is the
// chunk counter plus a flag for the final chunk; the header is the additional
// data of every chunk.
package seal

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"runtime"

	"github.com/ericlagergren/aegis"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/sys/cpu"
)

// Algorithm names a cipher the owner can choose.
type Algorithm string

const (
	AES256GCM         Algorithm = "aes-256-gcm"
	XChaCha20Poly1305 Algorithm = "xchacha20-poly1305"
	AEGIS256          Algorithm = "aegis-256"
)

// Algorithms lists every choice. Nothing is encrypted unless one is picked.
func Algorithms() []Algorithm { return []Algorithm{AES256GCM, XChaCha20Poly1305, AEGIS256} }

// identifiers stored in files; never reuse or renumber one
var ids = map[Algorithm]byte{AES256GCM: 1, XChaCha20Poly1305: 2, AEGIS256: 3}

const (
	magic       = "NBSEAL\x00\x01"
	chunkSize   = 64 << 10
	dataKeySize = 32
	maxWrapped  = 16 << 10
)

var (
	// ErrDamaged means the file does not open: it was changed or cut short,
	// or it was sealed under another key.
	ErrDamaged = errors.New("seal: the file is damaged, incomplete, or was made with another key")
	// ErrNoKey means none of the configured keys made this file.
	ErrNoKey  = errors.New("seal: the key that made this file is not configured")
	errFormat = errors.New("seal: not a supported encrypted file")
)

// Wrapper protects the data key of each file: a local key, or a key manager.
// header is authenticated together with the data key.
type Wrapper interface {
	Wrap(ctx context.Context, dataKey, header []byte) (keyID string, wrapped []byte, err error)
	Unwrap(ctx context.Context, keyID string, wrapped, header []byte) ([]byte, error)
}

// hardwareAES reports whether AES rounds run in constant time here.
func hardwareAES() bool {
	switch runtime.GOARCH {
	case "amd64":
		return cpu.X86.HasAES && cpu.X86.HasSSE41
	case "arm64":
		return runtime.GOOS == "darwin" || cpu.ARM64.HasAES
	}
	return false
}

// Available says why an algorithm cannot be used to encrypt on this machine.
func Available(a Algorithm) error {
	if _, ok := ids[a]; !ok {
		return fmt.Errorf("seal: unknown algorithm %q, choose one of %v", a, Algorithms())
	}
	if a == AEGIS256 && !hardwareAES() {
		return errors.New("seal: aegis-256 needs AES instructions, which this processor does not offer; choose xchacha20-poly1305")
	}
	return nil
}

func newAEAD(id byte, key []byte) (cipher.AEAD, error) {
	switch id {
	case 1:
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		return cipher.NewGCM(block)
	case 2:
		return chacha20poly1305.NewX(key)
	case 3:
		return aegis.New(key)
	}
	return nil, errFormat
}

func nonce(a cipher.AEAD, n uint64, final bool) []byte {
	b := make([]byte, a.NonceSize())
	binary.BigEndian.PutUint64(b[len(b)-9:], n)
	if final {
		b[len(b)-1] = 1
	}
	return b
}

type writer struct {
	w      io.Writer
	aead   cipher.AEAD
	header []byte
	buf    []byte
	out    []byte
	n      uint64
	err    error
	closed bool
}

// NewWriter encrypts what is written to it into w. Close writes the final
// chunk and must succeed; it does not close w.
func NewWriter(ctx context.Context, w io.Writer, a Algorithm, keys Wrapper) (io.WriteCloser, error) {
	if err := Available(a); err != nil {
		return nil, err
	}
	key := make([]byte, dataKeySize)
	defer clear(key)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	prefix := append([]byte(magic), ids[a])
	keyID, wrapped, err := keys.Wrap(ctx, key, prefix)
	if err != nil {
		return nil, err
	}
	if keyID == "" || len(keyID) > 255 || len(wrapped) == 0 || len(wrapped) > maxWrapped {
		return nil, errors.New("seal: the key wrapper returned an unusable key id or data key")
	}
	header := append(prefix, byte(len(keyID)))
	header = append(header, keyID...)
	header = binary.BigEndian.AppendUint16(header, uint16(len(wrapped)))
	header = append(header, wrapped...)
	aead, err := newAEAD(ids[a], key)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(header); err != nil {
		return nil, err
	}
	return &writer{w: w, aead: aead, header: header, buf: make([]byte, 0, chunkSize)}, nil
}

func (s *writer) flush(final bool) error {
	s.out = s.aead.Seal(s.out[:0], nonce(s.aead, s.n, final), s.buf, s.header)
	s.n++
	s.buf = s.buf[:0]
	_, err := s.w.Write(s.out)
	return err
}

func (s *writer) Write(p []byte) (int, error) {
	if s.closed {
		return 0, errors.New("seal: write after close")
	}
	total := 0
	for len(p) > 0 && s.err == nil {
		// a full chunk is written only once more data shows it is not the last
		if len(s.buf) == chunkSize {
			if s.err = s.flush(false); s.err != nil {
				break
			}
		}
		n := copy(s.buf[len(s.buf):chunkSize], p)
		s.buf = s.buf[:len(s.buf)+n]
		p = p[n:]
		total += n
	}
	return total, s.err
}

func (s *writer) Close() error {
	if s.closed {
		return s.err
	}
	s.closed = true
	if s.err == nil {
		s.err = s.flush(true)
	}
	return s.err
}

// Header describes a sealed file without opening it.
type Header struct {
	Algorithm Algorithm
	KeyID     string
	raw       []byte
	wrapped   []byte
}

// IsSealed reports whether data begins like a sealed file of any version.
func IsSealed(data []byte) bool {
	return len(data) >= 7 && string(data[:7]) == magic[:7]
}

// ReadHeader consumes the header of a sealed file.
func ReadHeader(r io.Reader) (*Header, error) {
	h := &Header{}
	read := func(n int) ([]byte, error) {
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, ErrDamaged
		}
		h.raw = append(h.raw, b...)
		return b, nil
	}
	b, err := read(len(magic) + 2)
	if err != nil {
		return nil, err
	}
	if string(b[:len(magic)]) != magic {
		return nil, errFormat
	}
	for name, id := range ids {
		if id == b[len(magic)] {
			h.Algorithm = name
		}
	}
	if h.Algorithm == "" {
		return nil, errFormat
	}
	id, err := read(int(b[len(magic)+1]))
	if err != nil {
		return nil, err
	}
	h.KeyID = string(id)
	l, err := read(2)
	if err != nil {
		return nil, err
	}
	size := int(binary.BigEndian.Uint16(l))
	if size == 0 || size > maxWrapped {
		return nil, ErrDamaged
	}
	if h.wrapped, err = read(size); err != nil {
		return nil, err
	}
	return h, nil
}

// ChunkSize is how much plaintext each chunk of a sealed file holds.
const ChunkSize = chunkSize

const tagSize = 16 // of every algorithm in format 1

// Opener reads a sealed file from any chunk, for ranged reads.
type Opener struct {
	aead   cipher.AEAD
	header []byte
}

// OpenHeader consumes the header from r and unwraps the file's data key.
func OpenHeader(ctx context.Context, r io.Reader, keys Wrapper) (*Opener, error) {
	h, err := ReadHeader(r)
	if err != nil {
		return nil, err
	}
	key, err := keys.Unwrap(ctx, h.KeyID, h.wrapped, h.raw[:len(magic)+1])
	if err != nil {
		return nil, err
	}
	defer clear(key)
	if len(key) != dataKeySize {
		return nil, ErrDamaged
	}
	aead, err := newAEAD(ids[h.Algorithm], key)
	if err != nil {
		return nil, err
	}
	return &Opener{aead: aead, header: h.raw}, nil
}

// Offset is where a chunk starts in the sealed file.
func (o *Opener) Offset(chunk int64) int64 {
	return int64(len(o.header)) + chunk*(chunkSize+tagSize)
}

// PlainSize is the size of the content of a sealed file of the given size.
// It is authenticated only by reading the final chunk.
func (o *Opener) PlainSize(sealedSize int64) (int64, error) {
	body := sealedSize - int64(len(o.header))
	full, rest := body/(chunkSize+tagSize), body%(chunkSize+tagSize)
	if body < tagSize || (rest > 0 && rest < tagSize) {
		return 0, ErrDamaged
	}
	if rest > 0 {
		rest -= tagSize
	}
	return full*chunkSize + rest, nil
}

// From decrypts r, which starts at Offset(chunk) and runs to the end of the file.
func (o *Opener) From(r io.Reader, chunk int64) io.Reader {
	br, ok := r.(*bufio.Reader)
	if !ok {
		br = bufio.NewReaderSize(r, 4096)
	}
	return &reader{r: br, aead: o.aead, header: o.header, n: uint64(chunk), buf: make([]byte, chunkSize+tagSize)}
}

type reader struct {
	r      *bufio.Reader
	aead   cipher.AEAD
	header []byte
	buf    []byte
	plain  []byte
	n      uint64
	done   bool
	err    error
}

// NewReader decrypts a sealed stream. Each byte it returns is authenticated,
// but only reaching io.EOF shows that the file is whole: use nothing before it.
func NewReader(ctx context.Context, r io.Reader, keys Wrapper) (io.Reader, error) {
	br := bufio.NewReaderSize(r, 4096)
	o, err := OpenHeader(ctx, br, keys)
	if err != nil {
		return nil, err
	}
	return o.From(br, 0), nil
}

func (s *reader) Read(p []byte) (int, error) {
	for len(s.plain) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		if s.done {
			return 0, io.EOF
		}
		s.next()
	}
	n := copy(p, s.plain)
	s.plain = s.plain[n:]
	return n, nil
}

func (s *reader) next() {
	n, err := io.ReadFull(s.r, s.buf)
	final := false
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		final = true
	case err != nil:
		s.err = err
		return
	default:
		if _, err := s.r.Peek(1); errors.Is(err, io.EOF) {
			final = true
		} else if err != nil {
			s.err = err
			return
		}
	}
	if n < s.aead.Overhead() {
		s.err = ErrDamaged
		return
	}
	plain, err := s.aead.Open(s.buf[:0], nonce(s.aead, s.n, final), s.buf[:n], s.header)
	if err != nil {
		s.err = ErrDamaged
		return
	}
	s.plain, s.done = plain, final
	s.n++
}
