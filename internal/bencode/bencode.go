// Package bencode decodes bencoded data (BEP 3) and keeps the raw bytes of the
// top-level "info" dictionary so the v1 infohash can be computed exactly.
package bencode

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strconv"
)

// Dict is a decoded dictionary. Byte strings are returned as string.
type Dict = map[string]any

var ErrSyntax = errors.New("bencode: invalid data")

// MaxDepth limits nesting to keep hostile input from exhausting the stack.
const MaxDepth = 64

type decoder struct {
	data  []byte
	pos   int
	depth int
	// raw spans of the top-level "info" value
	infoStart, infoEnd int
}

// Decode parses one bencoded value. When the value is a dictionary with an
// "info" key at top level, infoRaw holds its exact bytes.
func Decode(data []byte) (value any, infoRaw []byte, err error) {
	d := &decoder{data: data, infoStart: -1}
	defer func() {
		if r := recover(); r != nil {
			value, infoRaw, err = nil, nil, fmt.Errorf("%w: %v", ErrSyntax, r)
		}
	}()
	v, err := d.value(true)
	if err != nil {
		return nil, nil, err
	}
	if d.infoStart >= 0 {
		infoRaw = data[d.infoStart:d.infoEnd]
	}
	return v, infoRaw, nil
}

func (d *decoder) value(top bool) (any, error) {
	if d.pos >= len(d.data) {
		return nil, ErrSyntax
	}
	switch c := d.data[d.pos]; {
	case c == 'i':
		end := bytes.IndexByte(d.data[d.pos:], 'e')
		if end < 0 {
			return nil, ErrSyntax
		}
		n, err := strconv.ParseInt(string(d.data[d.pos+1:d.pos+end]), 10, 64)
		if err != nil {
			return nil, ErrSyntax
		}
		d.pos += end + 1
		return n, nil
	case c >= '0' && c <= '9':
		return d.str()
	case c == 'l':
		if d.depth++; d.depth > MaxDepth {
			return nil, ErrSyntax
		}
		d.pos++
		list := []any{}
		for {
			if d.pos >= len(d.data) {
				return nil, ErrSyntax
			}
			if d.data[d.pos] == 'e' {
				d.pos++
				d.depth--
				return list, nil
			}
			v, err := d.value(false)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
	case c == 'd':
		if d.depth++; d.depth > MaxDepth {
			return nil, ErrSyntax
		}
		d.pos++
		dict := Dict{}
		for {
			if d.pos >= len(d.data) {
				return nil, ErrSyntax
			}
			if d.data[d.pos] == 'e' {
				d.pos++
				d.depth--
				return dict, nil
			}
			k, err := d.str()
			if err != nil {
				return nil, err
			}
			start := d.pos
			v, err := d.value(false)
			if err != nil {
				return nil, err
			}
			if top && k == "info" {
				d.infoStart, d.infoEnd = start, d.pos
			}
			dict[k] = v
		}
	default:
		return nil, ErrSyntax
	}
}

func (d *decoder) str() (string, error) {
	colon := bytes.IndexByte(d.data[d.pos:], ':')
	if colon < 0 {
		return "", ErrSyntax
	}
	n, err := strconv.Atoi(string(d.data[d.pos : d.pos+colon]))
	if err != nil || n < 0 {
		return "", ErrSyntax
	}
	start := d.pos + colon + 1
	if start+n > len(d.data) {
		return "", ErrSyntax
	}
	d.pos = start + n
	return string(d.data[start:d.pos]), nil
}

// Encode bencodes strings, []byte, integers, lists and dictionaries (keys sorted).
func Encode(v any) []byte {
	var b bytes.Buffer
	encode(&b, v)
	return b.Bytes()
}

func encode(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case string:
		b.WriteString(strconv.Itoa(len(x)))
		b.WriteByte(':')
		b.WriteString(x)
	case []byte:
		b.WriteString(strconv.Itoa(len(x)))
		b.WriteByte(':')
		b.Write(x)
	case int:
		fmt.Fprintf(b, "i%de", x)
	case int64:
		fmt.Fprintf(b, "i%de", x)
	case []any:
		b.WriteByte('l')
		for _, e := range x {
			encode(b, e)
		}
		b.WriteByte('e')
	case Dict:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('d')
		for _, k := range keys {
			encode(b, k)
			encode(b, x[k])
		}
		b.WriteByte('e')
	default:
		panic(fmt.Sprintf("bencode: unsupported type %T", v))
	}
}
