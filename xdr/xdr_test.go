package xdr

import (
	"bytes"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	e := NewEncoder(nil)
	e.Uint32(0xdeadbeef)
	e.Uint64(1<<63 + 5)
	e.Int64(-2)
	e.Bool(true)
	e.Bool(false)
	e.Opaque([]byte("abcde"))
	e.Opaque(nil)
	e.String("hello world!")
	e.Fixed([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	e.Fixed([]byte{9})
	at := e.Len()
	e.Uint32(0)
	e.SetUint32(at, 77)
	if e.Len()%4 != 0 {
		t.Errorf("encoded length %d is not a multiple of 4", e.Len())
	}

	d := NewDecoder(e.Bytes())
	if v := d.Uint32(); v != 0xdeadbeef {
		t.Errorf("Uint32 = %#x", v)
	}
	if v := d.Uint64(); v != 1<<63+5 {
		t.Errorf("Uint64 = %d", v)
	}
	if v := d.Int64(); v != -2 {
		t.Errorf("Int64 = %d", v)
	}
	if !d.Bool() || d.Bool() {
		t.Error("Bool")
	}
	if v := d.Opaque(5); string(v) != "abcde" {
		t.Errorf("Opaque = %q", v)
	}
	if v := d.Opaque(5); v == nil || len(v) != 0 {
		t.Errorf("empty Opaque = %v", v)
	}
	if v := d.String(100); v != "hello world!" {
		t.Errorf("String = %q", v)
	}
	if v := d.Fixed(8); !bytes.Equal(v, []byte{1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Errorf("Fixed = %v", v)
	}
	if v := d.Fixed(1); !bytes.Equal(v, []byte{9}) {
		t.Errorf("Fixed = %v", v)
	}
	if v := d.Uint32(); v != 77 {
		t.Errorf("Uint32 = %d", v)
	}
	if d.Err() != nil || len(d.Remaining()) != 0 {
		t.Errorf("err = %v, %d bytes left", d.Err(), len(d.Remaining()))
	}
	// Reading past the end fails, and keeps failing.
	if d.Uint32() != 0 || d.Err() == nil {
		t.Error("read past the end succeeded")
	}
	if d.Uint64() != 0 || d.Opaque(10) != nil || d.Bool() || d.Count(1) != 0 {
		t.Error("a failed decoder returned data")
	}
}

func TestMalformed(t *testing.T) {
	for name, fn := range map[string]func(d *Decoder){
		"short uint32":          func(d *Decoder) { NewDecoder([]byte{1, 2, 3}).Uint32(); d.buf = []byte{1}; d.Uint32() },
		"short uint64":          func(d *Decoder) { d.buf = make([]byte, 7); d.Uint64() },
		"bool 2":                func(d *Decoder) { d.buf = []byte{0, 0, 0, 2}; d.Bool() },
		"opaque over the limit": func(d *Decoder) { d.buf = []byte{0, 0, 0, 5, 1, 2, 3, 4, 5, 0, 0, 0}; d.Opaque(4) },
		"opaque truncated":      func(d *Decoder) { d.buf = []byte{0, 0, 0, 5, 1, 2}; d.Opaque(10) },
		"opaque without pad":    func(d *Decoder) { d.buf = []byte{0, 0, 0, 5, 1, 2, 3, 4, 5}; d.Opaque(10) },
		"opaque huge":           func(d *Decoder) { d.buf = []byte{0xff, 0xff, 0xff, 0xff}; d.Opaque(1 << 30) },
		"count too large":       func(d *Decoder) { d.buf = []byte{0, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0, 0}; d.Count(8) },
		"negative fixed":        func(d *Decoder) { d.buf = make([]byte, 8); d.Fixed(-1) },
	} {
		d := NewDecoder(nil)
		fn(d)
		if d.Err() == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	d := NewDecoder([]byte{0, 0, 0, 2, 0, 0, 0, 1, 0, 0, 0, 2})
	if n := d.Count(4); n != 2 || d.Err() != nil {
		t.Errorf("Count = %d, %v", n, d.Err())
	}
}

func FuzzDecoder(f *testing.F) {
	f.Add([]byte{0, 0, 0, 5, 1, 2, 3, 4, 5, 0, 0, 0, 0, 0, 0, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		d := NewDecoder(data)
		for d.Err() == nil && len(d.Remaining()) > 0 {
			switch d.Uint32() % 6 {
			case 0:
				d.Uint64()
			case 1:
				d.Opaque(1024)
			case 2:
				d.Bool()
			case 3:
				d.Fixed(int(int32(d.Uint32())))
			case 4:
				d.Count(4)
			case 5:
				d.String(16)
			}
		}
	})
}
