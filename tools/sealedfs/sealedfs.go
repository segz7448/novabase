// Package sealedfs encrypts stored files underneath the filesystem API, so
// that uploads, downloads, ranged requests and thumbnails work unchanged.
//
// Every new object is sealed (see tools/seal). Objects written before
// encryption was turned on stay readable as they are. Sizes, names, content
// types and metadata stay visible to whoever can read the storage.
package sealedfs

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/segz7448/novabase/tools/filesystem/blob"
	"github.com/segz7448/novabase/tools/seal"
)

const storeKey = "novabase.fileCipher"

// Cipher is the owner's choice for stored files.
type Cipher struct {
	Algorithm seal.Algorithm // empty: write in the clear, still open old files
	Keys      seal.Wrapper
}

type store interface {
	Get(string) any
	Set(string, any)
}

// Install makes the cipher known to code that writes its own copies of files.
func Install(s store, c *Cipher) { s.Set(storeKey, c) }

// From returns the installed cipher, or nil when encryption is not configured.
func From(s interface{ Get(string) any }) *Cipher {
	c, _ := s.Get(storeKey).(*Cipher)
	return c
}

// Encrypts reports whether new files are encrypted.
func (c *Cipher) Encrypts() bool { return c != nil && c.Algorithm != "" }

// NewWriter seals into w. Only call it when Encrypts is true.
func (c *Cipher) NewWriter(ctx context.Context, w io.Writer) (io.WriteCloser, error) {
	return seal.NewWriter(ctx, w, c.Algorithm, c.Keys)
}

// Reader returns the content of r, which may or may not be sealed. A nil
// Cipher passes a plain file through and refuses a sealed one.
func (c *Cipher) Reader(ctx context.Context, r io.Reader) (io.Reader, error) {
	br := bufio.NewReader(r)
	head, _ := br.Peek(8)
	if !seal.IsSealed(head) {
		return br, nil
	}
	if c == nil {
		return nil, errors.New("the file is encrypted and no file key is configured")
	}
	return seal.NewReader(ctx, br, c.Keys)
}

// Wrap adds the cipher to a storage driver.
func (c *Cipher) Wrap(d blob.Driver) blob.Driver { return &driver{Driver: d, c: c} }

type driver struct {
	blob.Driver
	c *Cipher
}

type reader struct {
	io.Reader
	io.Closer
	attrs blob.ReaderAttributes
}

func (r *reader) Attributes() *blob.ReaderAttributes { return &r.attrs }

// open reads the start of an object. A plain one yields a nil opener.
func (d *driver) open(ctx context.Context, key string) (blob.DriverReader, *bufio.Reader, *seal.Opener, error) {
	raw, err := d.Driver.NewRangeReader(ctx, key, 0, -1)
	if err != nil {
		return nil, nil, nil, err
	}
	br := bufio.NewReader(raw)
	head, err := br.Peek(8)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, nil, errors.Join(err, raw.Close())
	}
	if !seal.IsSealed(head) {
		return raw, br, nil, nil
	}
	o, err := seal.OpenHeader(ctx, br, d.c.Keys)
	if err != nil {
		return nil, nil, nil, errors.Join(err, raw.Close())
	}
	return raw, br, o, nil
}

func (d *driver) NewRangeReader(ctx context.Context, key string, offset, length int64) (blob.DriverReader, error) {
	raw, br, o, err := d.open(ctx, key)
	if err != nil {
		return nil, err
	}
	if o == nil {
		if offset == 0 && length < 0 {
			return &reader{br, raw, *raw.Attributes()}, nil
		}
		if err := raw.Close(); err != nil {
			return nil, err
		}
		return d.Driver.NewRangeReader(ctx, key, offset, length)
	}
	attrs := *raw.Attributes()
	if attrs.Size, err = o.PlainSize(attrs.Size); err != nil {
		return nil, errors.Join(err, raw.Close())
	}

	var plain io.Reader
	var closer io.Closer = raw
	chunk := offset / seal.ChunkSize
	switch {
	case offset >= attrs.Size && attrs.Size > 0:
		plain = bytes.NewReader(nil)
	case chunk == 0:
		plain = o.From(br, 0)
	default:
		if err := raw.Close(); err != nil {
			return nil, err
		}
		part, err := d.Driver.NewRangeReader(ctx, key, o.Offset(chunk), -1)
		if err != nil {
			return nil, err
		}
		plain, closer = o.From(part, chunk), part
	}
	if skip := offset % seal.ChunkSize; skip > 0 && offset < attrs.Size {
		if _, err := io.CopyN(io.Discard, plain, skip); err != nil {
			return nil, errors.Join(err, closer.Close())
		}
	}
	if length >= 0 {
		plain = io.LimitReader(plain, length)
	}
	return &reader{plain, closer, attrs}, nil
}

func (d *driver) Attributes(ctx context.Context, key string) (*blob.Attributes, error) {
	a, err := d.Driver.Attributes(ctx, key)
	if err != nil {
		return nil, err
	}
	raw, _, o, err := d.open(ctx, key)
	if err != nil {
		return nil, err
	}
	if err := raw.Close(); err != nil {
		return nil, err
	}
	if o != nil {
		out := *a
		if out.Size, err = o.PlainSize(a.Size); err != nil {
			return nil, err
		}
		out.MD5 = nil // of the stored bytes, not of the content
		return &out, nil
	}
	return a, nil
}

func (d *driver) NewTypedWriter(ctx context.Context, key, contentType string, opts *blob.WriterOptions) (blob.DriverWriter, error) {
	// cancelling is how a driver is told to drop what it has, not commit it
	ctx, cancel := context.WithCancel(ctx)
	copied := *opts
	if d.c.Encrypts() {
		copied.ContentMD5 = nil // the portable writer has the plaintext's
	}
	under, err := d.Driver.NewTypedWriter(ctx, key, contentType, &copied)
	if err != nil {
		cancel()
		return nil, err
	}
	w := &writer{under: under, cancel: cancel}
	if !d.c.Encrypts() {
		w.out = &plainOnly{w: under}
		return w, nil
	}
	sealed, err := d.c.NewWriter(ctx, under)
	if err != nil {
		cancel()
		return nil, errors.Join(err, under.Close())
	}
	w.out, w.sealed = sealed, sealed
	return w, nil
}

type writer struct {
	under  blob.DriverWriter
	out    io.Writer
	sealed io.Closer
	cancel context.CancelFunc
	err    error
}

func (w *writer) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.out.Write(p)
	w.err = err
	return n, err
}

func (w *writer) Close() error {
	defer w.cancel()
	if w.err == nil && w.sealed != nil {
		w.err = w.sealed.Close()
	}
	if w.err != nil {
		w.cancel()
		return errors.Join(w.err, w.under.Close())
	}
	return w.under.Close()
}

// plainOnly refuses, while encryption is off but keys are still configured, a
// new file that would later be taken for one of ours and decrypted.
type plainOnly struct {
	w    io.Writer
	head []byte
}

func (p *plainOnly) Write(b []byte) (int, error) {
	if len(p.head) < 8 {
		p.head = append(p.head, b[:min(len(b), 8-len(p.head))]...)
		if seal.IsSealed(p.head) {
			return 0, errors.New("an already encrypted file cannot be stored while file encryption is off")
		}
	}
	return p.w.Write(b)
}
