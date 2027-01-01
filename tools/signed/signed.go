// Package signed puts a post-quantum signature on a file and checks it before
// the content is used.
//
//	"NBSIGN\x00\x01" | content | signature | key id[16] | algorithm[1] |
//	signature length[4] | "NBSIGEND"
package signed

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"

	"github.com/cloudflare/circl/sign/slhdsa"
	"github.com/segz7448/novabase/tools/seal"
)

const (
	magic   = "NBSIGN\x00\x01"
	end     = "NBSIGEND"
	trailer = 16 + 1 + 4 + len(end)
	context = "novabase-signed-file\x00\x01"

	privateKind = "signing-private"
	publicKind  = "signing-public"
)

var (
	// ErrSignature means the file or its signature was changed or cut short.
	ErrSignature = errors.New("signed: the signature does not match the file")
	// ErrUnknownSigner means no configured key signed the file.
	ErrUnknownSigner = errors.New("signed: the file was signed by a key that is not trusted here")
)

// identifiers stored in files; never reuse or renumber one
var ids = map[string]byte{"ml-dsa-65": 1, "ml-dsa-87": 2, "slh-dsa-sha2-128s": 3}

// Algorithms lists the signature choices.
func Algorithms() []string { return []string{"ml-dsa-65", "ml-dsa-87", "slh-dsa-sha2-128s"} }

type Key struct {
	algorithm string
	id        string
	sign      func([]byte) ([]byte, error) // nil for a public key
	verify    func(message, signature []byte) bool
}

// Algorithm names the key's signature scheme.
func (k *Key) Algorithm() string { return k.algorithm }

func keyID(public []byte) string {
	sum := sha256.Sum256(public)
	return hex.EncodeToString(sum[:8])
}

func mldsaParams(algorithm string) mldsa.Parameters {
	if algorithm == "ml-dsa-87" {
		return mldsa.MLDSA87()
	}
	return mldsa.MLDSA65()
}

// Generate writes a new private key to path and its public key to path+".pub".
func Generate(path, algorithm string) error {
	var private, public []byte
	switch algorithm {
	case "ml-dsa-65", "ml-dsa-87":
		k, err := mldsa.GenerateKey(mldsaParams(algorithm))
		if err != nil {
			return err
		}
		private, public = k.Bytes(), k.PublicKey().Bytes()
	case "slh-dsa-sha2-128s":
		scheme := slhdsa.SHA2_128s.Scheme()
		pub, priv, err := scheme.GenerateKey()
		if err != nil {
			return err
		}
		if private, err = priv.MarshalBinary(); err != nil {
			return err
		}
		if public, err = pub.MarshalBinary(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("signed: unknown algorithm %q, choose one of %v", algorithm, Algorithms())
	}
	defer clear(private)
	if err := seal.WriteTypedKey(path, privateKind, algorithm, private, true); err != nil {
		return err
	}
	return seal.WriteTypedKey(path+".pub", publicKind, algorithm, public, false)
}

// ReadKey reads either half of a signing key.
func ReadKey(path string) (*Key, error) {
	kind, algorithm, data, ok, err := seal.ReadTypedKey(path)
	if err != nil {
		return nil, err
	}
	if !ok || (kind != privateKind && kind != publicKind) {
		return nil, fmt.Errorf("signed: %s is not a signing key", path)
	}
	invalid := fmt.Errorf("signed: %s holds an invalid key", path)
	private := kind == privateKind
	k := &Key{algorithm: algorithm}
	switch algorithm {
	case "ml-dsa-65", "ml-dsa-87":
		var public *mldsa.PublicKey
		if private {
			sk, err := mldsa.NewPrivateKey(mldsaParams(algorithm), data)
			if err != nil {
				return nil, invalid
			}
			public = sk.PublicKey()
			k.sign = func(m []byte) ([]byte, error) { return sk.Sign(nil, m, &mldsa.Options{}) }
		} else if public, err = mldsa.NewPublicKey(mldsaParams(algorithm), data); err != nil {
			return nil, invalid
		}
		k.id = keyID(public.Bytes())
		k.verify = func(m, sig []byte) bool { return mldsa.Verify(public, m, sig, &mldsa.Options{}) == nil }
	case "slh-dsa-sha2-128s":
		scheme := slhdsa.SHA2_128s.Scheme()
		var publicBytes []byte
		if private {
			sk, err := scheme.UnmarshalBinaryPrivateKey(data)
			if err != nil {
				return nil, invalid
			}
			pub, ok := sk.Public().(interface{ MarshalBinary() ([]byte, error) })
			if !ok {
				return nil, invalid
			}
			if publicBytes, err = pub.MarshalBinary(); err != nil {
				return nil, invalid
			}
			k.sign = func(m []byte) ([]byte, error) { return scheme.Sign(sk, m, nil), nil }
		} else {
			publicBytes = data
		}
		public, err := scheme.UnmarshalBinaryPublicKey(publicBytes)
		if err != nil {
			return nil, invalid
		}
		k.id = keyID(publicBytes)
		k.verify = func(m, sig []byte) bool { return scheme.Verify(public, m, sig, nil) }
	default:
		return nil, fmt.Errorf("signed: unknown algorithm %q", algorithm)
	}
	return k, nil
}

// IsSigned reports whether data begins like a signed file.
func IsSigned(data []byte) bool { return len(data) >= 6 && string(data[:6]) == magic[:6] }

func message(algorithm byte, digest []byte) []byte {
	return append(append([]byte(context), algorithm), digest...)
}

type writer struct {
	w    io.Writer
	key  *Key
	hash hash.Hash
	err  error
	done bool
}

// NewWriter signs what is written to it. Close adds the signature and must
// succeed; it does not close w.
func NewWriter(w io.Writer, key *Key) (io.WriteCloser, error) {
	if key.sign == nil {
		return nil, errors.New("signed: signing needs the private key")
	}
	if _, err := io.WriteString(w, magic); err != nil {
		return nil, err
	}
	return &writer{w: w, key: key, hash: sha512.New()}, nil
}

func (s *writer) Write(p []byte) (int, error) {
	if s.err != nil || s.done {
		return 0, errors.Join(s.err, errors.New("signed: write after close or failure"))
	}
	n, err := s.w.Write(p)
	s.hash.Write(p[:n])
	s.err = err
	return n, err
}

func (s *writer) Close() error {
	if s.done || s.err != nil {
		return s.err
	}
	s.done = true
	id := ids[s.key.algorithm]
	sig, err := s.key.sign(message(id, s.hash.Sum(nil)))
	if err != nil {
		s.err = err
		return err
	}
	out := append(sig, s.key.id...)
	out = append(out, id)
	out = binary.BigEndian.AppendUint32(out, uint32(len(sig)))
	out = append(out, end...)
	_, s.err = s.w.Write(out)
	return s.err
}

// Source is a file that can be read twice.
type Source interface {
	io.ReaderAt
	io.Seeker
}

// Open returns the content of a signed file. With trusted keys, the whole file
// is verified before a byte is returned, and again as it is read. With none it
// returns the content unverified.
func Open(src Source, trusted []*Key) (io.Reader, error) {
	size, err := src.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	tail := make([]byte, trailer)
	if size < int64(len(magic)+trailer) {
		return nil, ErrSignature
	}
	if _, err := src.ReadAt(tail, size-int64(trailer)); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	sigLen := int64(binary.BigEndian.Uint32(tail[17:21]))
	body := size - int64(len(magic)+trailer) - sigLen
	if string(tail[21:]) != end || sigLen <= 0 || sigLen > 64<<10 || body < 0 {
		return nil, ErrSignature
	}
	head := make([]byte, len(magic))
	if _, err := src.ReadAt(head, 0); err != nil || string(head) != magic {
		return nil, ErrSignature
	}
	content := func() io.Reader { return io.NewSectionReader(src, int64(len(magic)), body) }
	if len(trusted) == 0 {
		return content(), nil
	}
	var key *Key
	for _, k := range trusted {
		if k.id == string(tail[:16]) && ids[k.algorithm] == tail[16] {
			key = k
		}
	}
	if key == nil {
		return nil, ErrUnknownSigner
	}
	sig := make([]byte, sigLen)
	if _, err := src.ReadAt(sig, int64(len(magic))+body); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	digest := sha512.New()
	if _, err := io.Copy(digest, content()); err != nil {
		return nil, err
	}
	want := digest.Sum(nil)
	if !key.verify(message(tail[16], want), sig) {
		return nil, ErrSignature
	}
	return &rechecked{r: content(), hash: sha512.New(), want: want}, nil
}

// rechecked fails if the file changes between verification and use.
type rechecked struct {
	r    io.Reader
	hash hash.Hash
	want []byte
}

func (c *rechecked) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.hash.Write(p[:n])
	if errors.Is(err, io.EOF) && !bytes.Equal(c.hash.Sum(nil), c.want) {
		return n, ErrSignature
	}
	return n, err
}
