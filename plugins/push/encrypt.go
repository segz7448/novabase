package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"

	"golang.org/x/crypto/hkdf"
)

// maxPlaintext keeps the encrypted record comfortably under the 4096 byte
// record size declared in the aes128gcm header.
const maxPlaintext = 3800

var errPayload = errors.New("push payload is too large")

func parsePublic(raw []byte) (*ecdh.PublicKey, error) {
	return ecdh.P256().NewPublicKey(raw)
}

func hkdfExpand(prk, info []byte, length int) []byte {
	out := make([]byte, length)
	// hkdf.Expand never fails for lengths within 255*32
	_, _ = io.ReadFull(hkdf.Expand(sha256.New, prk, info), out)
	return out
}

// encryptPlain applies RFC 8291 message encryption with the aes128gcm
// content coding (RFC 8188) as a single record. uaPub is the subscription's
// uncompressed p256dh key and authSecret its 16 byte authentication secret.
func encryptPlain(uaPub, authSecret, plaintext []byte) ([]byte, error) {
	if len(plaintext) == 0 || len(plaintext) > maxPlaintext {
		return nil, errPayload
	}
	peer, err := parsePublic(uaPub)
	if err != nil {
		return nil, errInput
	}
	local, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := local.ECDH(peer)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	asPub := local.PublicKey().Bytes()

	// RFC 8291 section 3.3: combine the shared secret with the
	// authentication secret and bind both public keys into the IKM.
	mac := hmac.New(sha256.New, authSecret)
	mac.Write(shared)
	prkKey := mac.Sum(nil)
	keyInfo := append([]byte("WebPush: info\x00"), uaPub...)
	keyInfo = append(keyInfo, asPub...)
	ikm := hkdfExpand(prkKey, keyInfo, 32)

	// RFC 8188 section 2.3: content encryption key and nonce.
	mac = hmac.New(sha256.New, salt)
	mac.Write(ikm)
	prk := mac.Sum(nil)
	cek := hkdfExpand(prk, []byte("Content-Encoding: aes128gcm\x00"), 16)
	nonce := hkdfExpand(prk, []byte("Content-Encoding: nonce\x00"), 12)

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// single record: the data, then the 0x02 last-record delimiter
	plain := make([]byte, 0, len(plaintext)+1)
	plain = append(plain, plaintext...)
	plain = append(plain, 0x02)
	ciphertext := g.Seal(nil, nonce, plain, nil)

	rs := uint32(len(plain) + 16) // record size covers data, delimiter and tag
	body := make([]byte, 0, 16+4+1+len(asPub)+len(ciphertext))
	body = append(body, salt...)
	var rsb [4]byte
	binary.BigEndian.PutUint32(rsb[:], rs)
	body = append(body, rsb[:]...)
	body = append(body, byte(len(asPub)))
	body = append(body, asPub...)
	body = append(body, ciphertext...)
	return body, nil
}
