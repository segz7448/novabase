package seal

import (
	"context"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
)

// Hybrid post-quantum key establishment: a lattice KEM (ML-KEM) and an
// elliptic curve together, through HPKE. A file is sealed to a public key, so
// the machine that writes it need not be able to read it.
var hybrids = map[string]func() hpke.KEM{
	"mlkem768-x25519": hpke.MLKEM768X25519,
	"mlkem768-p256":   hpke.MLKEM768P256,
	"mlkem1024-p384":  hpke.MLKEM1024P384,
}

// HybridAlgorithms lists the choices for recipient keys.
func HybridAlgorithms() []string {
	out := make([]string, 0, len(hybrids))
	for name := range hybrids {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

const (
	recipientPrivate = "recipient-private"
	recipientPublic  = "recipient-public"
)

// HybridKey is a recipient key. Without its private half it can only seal.
type HybridKey struct {
	id      string
	public  hpke.PublicKey
	private hpke.PrivateKey
}

// GenerateHybridKey writes a new private key to path and its public key to
// path + ".pub".
func GenerateHybridKey(path, algorithm string) error {
	kem, ok := hybrids[algorithm]
	if !ok {
		return fmt.Errorf("seal: unknown recipient algorithm %q, choose one of %v", algorithm, HybridAlgorithms())
	}
	private, err := kem().GenerateKey()
	if err != nil {
		return err
	}
	data, err := private.Bytes()
	if err != nil {
		return err
	}
	defer clear(data)
	if err := WriteTypedKey(path, recipientPrivate, algorithm, data, true); err != nil {
		return err
	}
	return WriteTypedKey(path+".pub", recipientPublic, algorithm, private.PublicKey().Bytes(), false)
}

func newHybridKey(kind, algorithm string, data []byte) (*HybridKey, error) {
	kem, ok := hybrids[algorithm]
	if !ok {
		return nil, fmt.Errorf("seal: unknown recipient algorithm %q", algorithm)
	}
	k := &HybridKey{}
	var err error
	switch kind {
	case recipientPrivate:
		if k.private, err = kem().NewPrivateKey(data); err != nil {
			return nil, errors.New("seal: the recipient private key is invalid")
		}
		k.public = k.private.PublicKey()
	case recipientPublic:
		if k.public, err = kem().NewPublicKey(data); err != nil {
			return nil, errors.New("seal: the recipient public key is invalid")
		}
	default:
		return nil, fmt.Errorf("seal: a %s key is not a recipient key", kind)
	}
	sum := sha256.Sum256(k.public.Bytes())
	k.id = "pq-" + hex.EncodeToString(sum[:8])
	return k, nil
}

// ReadHybridKey reads either half of a recipient key.
func ReadHybridKey(path string) (*HybridKey, error) {
	kind, algorithm, data, ok, err := ReadTypedKey(path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("seal: %s is not a recipient key", path)
	}
	return newHybridKey(kind, algorithm, data)
}

func info(header []byte, id string) []byte {
	return append(append([]byte("novabase/seal/hpke/v1\x00"), header...), id...)
}

// Wrap implements Wrapper.
func (k *HybridKey) Wrap(_ context.Context, dataKey, header []byte) (string, []byte, error) {
	out, err := hpke.Seal(k.public, hpke.HKDFSHA256(), hpke.AES256GCM(), info(header, k.id), dataKey)
	return k.id, out, err
}

// Unwrap implements Wrapper.
func (k *HybridKey) Unwrap(_ context.Context, keyID string, wrapped, header []byte) ([]byte, error) {
	if keyID != k.id {
		return nil, ErrNoKey
	}
	if k.private == nil {
		return nil, errors.New("seal: opening this file needs the recipient's private key")
	}
	key, err := hpke.Open(k.private, hpke.HKDFSHA256(), hpke.AES256GCM(), info(header, k.id), wrapped)
	if err != nil {
		return nil, ErrDamaged
	}
	return key, nil
}

// Ring holds every configured local key. The primary one seals new files.
type Ring struct {
	primary   Wrapper
	symmetric *LocalKeys
	hybrid    []*HybridKey
}

// LoadRing reads key files (symmetric keys or recipient private keys) and
// recipient public keys. New files go to the first recipient if there is one,
// otherwise to the first key file.
func LoadRing(keyFiles, recipients []string) (*Ring, error) {
	r := &Ring{}
	var symmetric []string
	for _, path := range recipients {
		k, err := ReadHybridKey(path)
		if err != nil {
			return nil, err
		}
		if r.primary == nil {
			r.primary = k
		}
		r.hybrid = append(r.hybrid, k)
	}
	firstSymmetric := false
	for i, path := range keyFiles {
		_, _, _, typed, err := ReadTypedKey(path)
		if err != nil {
			return nil, err
		}
		if !typed {
			firstSymmetric = firstSymmetric || i == 0
			symmetric = append(symmetric, path)
			continue
		}
		k, err := ReadHybridKey(path)
		if err != nil {
			return nil, err
		}
		if k.private == nil {
			return nil, fmt.Errorf("seal: %s is a public key; name it as a recipient", path)
		}
		if r.primary == nil && i == 0 {
			r.primary = k
		}
		r.hybrid = append(r.hybrid, k)
	}
	if len(symmetric) > 0 {
		var err error
		if r.symmetric, err = LoadKeys(symmetric); err != nil {
			return nil, err
		}
		if r.primary == nil && firstSymmetric {
			r.primary = r.symmetric
		}
	}
	if r.primary == nil {
		return nil, errors.New("seal: no key given")
	}
	return r, nil
}

// Wrap implements Wrapper.
func (r *Ring) Wrap(ctx context.Context, dataKey, header []byte) (string, []byte, error) {
	return r.primary.Wrap(ctx, dataKey, header)
}

// Unwrap implements Wrapper. A recipient private key wins over its public one.
func (r *Ring) Unwrap(ctx context.Context, keyID string, wrapped, header []byte) ([]byte, error) {
	var needPrivate error
	for _, k := range r.hybrid {
		if k.id != keyID {
			continue
		}
		key, err := k.Unwrap(ctx, keyID, wrapped, header)
		if k.private != nil {
			return key, err
		}
		needPrivate = err
	}
	if needPrivate != nil {
		return nil, needPrivate
	}
	if r.symmetric != nil {
		return r.symmetric.Unwrap(ctx, keyID, wrapped, header)
	}
	return nil, ErrNoKey
}
