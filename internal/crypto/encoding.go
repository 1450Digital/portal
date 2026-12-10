// Package crypto implements Portal's cryptographic primitives as specified in
// docs/PROTOCOL.md: canonical encoding, AEAD envelopes, sealed boxes,
// domain-separated signatures and device keys.
//
// Everything here is built on the Go standard library plus
// golang.org/x/crypto/chacha20poly1305. Nothing in this package talks to the
// network or the disk.
package crypto

import (
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
)

// ErrMalformed is returned when a canonical encoding cannot be decoded.
var ErrMalformed = errors.New("crypto: malformed encoding")

// Enc implements the canonical encoding enc(...) from PROTOCOL.md §1.
// Byte strings and text are length-prefixed with a big-endian uint32;
// integers must be passed as uint64 and are written as 8 big-endian bytes.
// Any other field type is a programming error and panics.
func Enc(fields ...any) []byte {
	var out []byte
	for _, f := range fields {
		switch v := f.(type) {
		case []byte:
			out = binary.BigEndian.AppendUint32(out, uint32(len(v)))
			out = append(out, v...)
		case string:
			out = binary.BigEndian.AppendUint32(out, uint32(len(v)))
			out = append(out, v...)
		case uint64:
			out = binary.BigEndian.AppendUint64(out, v)
		default:
			panic(fmt.Sprintf("crypto.Enc: unsupported field type %T", f))
		}
	}
	return out
}

// Decoder reads fields written by Enc, in order. The first error sticks and
// is reported by Finish.
type Decoder struct {
	b   []byte
	err error
}

// NewDecoder returns a decoder over b.
func NewDecoder(b []byte) *Decoder { return &Decoder{b: b} }

// Bytes reads a length-prefixed byte string.
func (d *Decoder) Bytes() []byte {
	if d.err != nil {
		return nil
	}
	if len(d.b) < 4 {
		d.err = ErrMalformed
		return nil
	}
	n := binary.BigEndian.Uint32(d.b)
	d.b = d.b[4:]
	if uint64(len(d.b)) < uint64(n) {
		d.err = ErrMalformed
		return nil
	}
	v := d.b[:n:n]
	d.b = d.b[n:]
	return v
}

// Text reads a length-prefixed string.
func (d *Decoder) Text() string { return string(d.Bytes()) }

// Uint64 reads an 8-byte big-endian integer.
func (d *Decoder) Uint64() uint64 {
	if d.err != nil {
		return 0
	}
	if len(d.b) < 8 {
		d.err = ErrMalformed
		return 0
	}
	v := binary.BigEndian.Uint64(d.b)
	d.b = d.b[8:]
	return v
}

// Finish reports the first decoding error, or ErrMalformed if input remains.
func (d *Decoder) Finish() error {
	if d.err != nil {
		return d.err
	}
	if len(d.b) != 0 {
		return ErrMalformed
	}
	return nil
}

// idEncoding is lowercase RFC 4648 base32 without padding (PROTOCOL.md §1).
var idEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// EncodeID renders raw ID bytes in Portal's ID format.
func EncodeID(b []byte) string { return idEncoding.EncodeToString(b) }

// DecodeID parses an ID rendered by EncodeID.
func DecodeID(s string) ([]byte, error) {
	b, err := idEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("crypto: invalid id %q: %w", s, err)
	}
	return b, nil
}
