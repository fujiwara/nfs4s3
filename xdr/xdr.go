// Package xdr encodes and decodes the External Data Representation of
// RFC 4506, as far as NFS uses it.
package xdr

import (
	"encoding/binary"
	"errors"
)

// ErrBadXDR is the error of a Decoder whose input is truncated or malformed.
var ErrBadXDR = errors.New("xdr: malformed data")

// Decoder reads XDR items from a byte slice. After the first failure every
// read returns a zero value and Err reports the failure, so a caller decodes
// a whole structure and checks once.
type Decoder struct {
	buf []byte
	err error
}

// NewDecoder returns a decoder of buf. The decoder returns slices of buf
// without copying them.
func NewDecoder(buf []byte) *Decoder {
	return &Decoder{buf: buf}
}

// Err returns the first error of the decoder.
func (d *Decoder) Err() error { return d.err }

// Fail makes the decoder fail, for a caller that finds a value it cannot
// accept.
func (d *Decoder) Fail() {
	if d.err == nil {
		d.err = ErrBadXDR
	}
	d.buf = nil
}

// Remaining returns the bytes that have not been read.
func (d *Decoder) Remaining() []byte { return d.buf }

func (d *Decoder) take(n int) []byte {
	if d.err != nil || n < 0 || n > len(d.buf) {
		d.Fail()
		return nil
	}
	b := d.buf[:n:n]
	d.buf = d.buf[n:]
	return b
}

// Uint32 reads an unsigned 32-bit integer.
func (d *Decoder) Uint32() uint32 {
	b := d.take(4)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}

// Uint64 reads an unsigned 64-bit integer.
func (d *Decoder) Uint64() uint64 {
	b := d.take(8)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

// Int64 reads a signed 64-bit integer.
func (d *Decoder) Int64() int64 { return int64(d.Uint64()) }

// Bool reads a boolean. Values other than 0 and 1 are malformed.
func (d *Decoder) Bool() bool {
	switch d.Uint32() {
	case 0:
		return false
	case 1:
		return true
	}
	d.Fail()
	return false
}

// Fixed reads opaque data of a fixed length, with its padding.
func (d *Decoder) Fixed(n int) []byte {
	if n < 0 || n > len(d.buf) {
		d.Fail()
		return nil
	}
	b := d.take(n)
	if pad := -n & 3; pad > 0 {
		if d.take(pad) == nil {
			return nil
		}
	}
	return b
}

// Opaque reads opaque data of a variable length of at most max bytes.
func (d *Decoder) Opaque(max int) []byte {
	n := d.Uint32()
	if d.err != nil {
		return nil
	}
	if uint64(n) > uint64(max) {
		d.Fail()
		return nil
	}
	b := d.Fixed(int(n))
	if b == nil && d.err == nil {
		return []byte{}
	}
	return b
}

// String reads a string of at most max bytes.
func (d *Decoder) String(max int) string {
	return string(d.Opaque(max))
}

// Count reads the length of an array whose elements take at least
// elementSize bytes each, and fails if the input cannot hold that many.
// This keeps a forged length from causing a huge allocation.
func (d *Decoder) Count(elementSize int) int {
	n := d.Uint32()
	if d.err != nil {
		return 0
	}
	if uint64(n)*uint64(elementSize) > uint64(len(d.buf)) {
		d.Fail()
		return 0
	}
	return int(n)
}

// Encoder appends XDR items to a byte slice.
type Encoder struct {
	buf []byte
}

// NewEncoder returns an encoder that appends to buf.
func NewEncoder(buf []byte) *Encoder {
	return &Encoder{buf: buf}
}

// Bytes returns what has been encoded.
func (e *Encoder) Bytes() []byte { return e.buf }

// Len returns the number of bytes encoded.
func (e *Encoder) Len() int { return len(e.buf) }

// Truncate drops everything after the first n bytes.
func (e *Encoder) Truncate(n int) { e.buf = e.buf[:n] }

// Uint32 writes an unsigned 32-bit integer.
func (e *Encoder) Uint32(v uint32) {
	e.buf = binary.BigEndian.AppendUint32(e.buf, v)
}

// SetUint32 overwrites the 32-bit integer at offset off, which reserves a
// length that is only known later.
func (e *Encoder) SetUint32(off int, v uint32) {
	binary.BigEndian.PutUint32(e.buf[off:], v)
}

// Uint64 writes an unsigned 64-bit integer.
func (e *Encoder) Uint64(v uint64) {
	e.buf = binary.BigEndian.AppendUint64(e.buf, v)
}

// Int64 writes a signed 64-bit integer.
func (e *Encoder) Int64(v int64) { e.Uint64(uint64(v)) }

// Bool writes a boolean.
func (e *Encoder) Bool(v bool) {
	if v {
		e.Uint32(1)
	} else {
		e.Uint32(0)
	}
}

var padding [3]byte

// Fixed writes opaque data of a fixed length, with its padding.
func (e *Encoder) Fixed(b []byte) {
	e.buf = append(e.buf, b...)
	e.buf = append(e.buf, padding[:-len(b)&3]...)
}

// Opaque writes opaque data of a variable length.
func (e *Encoder) Opaque(b []byte) {
	e.Uint32(uint32(len(b)))
	e.Fixed(b)
}

// String writes a string.
func (e *Encoder) String(s string) {
	e.Uint32(uint32(len(s)))
	e.buf = append(e.buf, s...)
	e.buf = append(e.buf, padding[:-len(s)&3]...)
}

// Raw appends bytes that are already encoded.
func (e *Encoder) Raw(b []byte) {
	e.buf = append(e.buf, b...)
}
