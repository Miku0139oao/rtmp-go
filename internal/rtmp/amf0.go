package rtmp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"
)

// AMF0 type markers.
const (
	amfNumber      byte = 0x00
	amfBoolean     byte = 0x01
	amfString      byte = 0x02
	amfObject      byte = 0x03
	amfNull        byte = 0x05
	amfUndefined   byte = 0x06
	amfReference   byte = 0x07
	amfECMAArray   byte = 0x08
	amfObjectEnd   byte = 0x09
	amfStrictArray byte = 0x0A
	amfDate        byte = 0x0B
	amfLongString  byte = 0x0C
	amfUnsupported byte = 0x0D
	amfXMLDocument byte = 0x0F
	amfTypedObject byte = 0x10
	amfAVMPlus     byte = 0x11
)

// Object is an AMF0 anonymous object.
type Object map[string]any

// ECMAArray is an AMF0 ECMA (associative) array.
type ECMAArray map[string]any

// StrictArray is an AMF0 strict (dense) array.
type StrictArray []any

// Undefined is the AMF0 undefined value.
type Undefined struct{}

// Date is an AMF0 date value.
type Date struct {
	Time     time.Time
	Timezone int16
}

// TypedObject is an AMF0 typed object.
type TypedObject struct {
	ClassName  string
	Properties map[string]any
}

// ErrAMF0Decode indicates malformed AMF0 data.
var ErrAMF0Decode = errors.New("amf0: decode error")

// Decoder safety limits. RTMP command/metadata payloads are tiny in practice;
// these caps prevent hostile peers from turning a single message into deep
// recursion (fatal stack overflow) or millions of decoded values (memory blowup).
const (
	maxAMFDepth    = 32
	maxAMFValues   = 1 << 18 // 262,144 values per message
	maxAMFPrealloc = 64      // initial capacity hint for strict arrays
)

// EncodeAMF0 encodes one or more values into a single AMF0 byte slice.
func EncodeAMF0(values ...any) ([]byte, error) {
	buf := make([]byte, 0, 128)
	for _, v := range values {
		var err error
		buf, err = encodeAMF0Value(buf, v)
		if err != nil {
			return nil, err
		}
	}
	return buf, nil
}

func encodeAMF0Value(buf []byte, v any) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return append(buf, amfNull), nil
	case Undefined:
		return append(buf, amfUndefined), nil
	case bool:
		if x {
			return append(buf, amfBoolean, 1), nil
		}
		return append(buf, amfBoolean, 0), nil
	case float64:
		buf = append(buf, amfNumber)
		return binary.BigEndian.AppendUint64(buf, math.Float64bits(x)), nil
	case float32:
		buf = append(buf, amfNumber)
		return binary.BigEndian.AppendUint64(buf, math.Float64bits(float64(x))), nil
	case int:
		return encodeAMF0Value(buf, float64(x))
	case int8:
		return encodeAMF0Value(buf, float64(x))
	case int16:
		return encodeAMF0Value(buf, float64(x))
	case int32:
		return encodeAMF0Value(buf, float64(x))
	case int64:
		return encodeAMF0Value(buf, float64(x))
	case uint:
		return encodeAMF0Value(buf, float64(x))
	case uint8:
		return encodeAMF0Value(buf, float64(x))
	case uint16:
		return encodeAMF0Value(buf, float64(x))
	case uint32:
		return encodeAMF0Value(buf, float64(x))
	case uint64:
		return encodeAMF0Value(buf, float64(x))
	case string:
		if len(x) > 0xFFFF {
			buf = append(buf, amfLongString)
			buf = binary.BigEndian.AppendUint32(buf, uint32(len(x)))
		} else {
			buf = append(buf, amfString)
			buf = binary.BigEndian.AppendUint16(buf, uint16(len(x)))
		}
		return append(buf, x...), nil
	case Object:
		buf = append(buf, amfObject)
		return encodeAMF0Properties(buf, map[string]any(x))
	case map[string]any:
		buf = append(buf, amfObject)
		return encodeAMF0Properties(buf, x)
	case ECMAArray:
		buf = append(buf, amfECMAArray)
		buf = binary.BigEndian.AppendUint32(buf, uint32(len(x)))
		return encodeAMF0Properties(buf, map[string]any(x))
	case StrictArray:
		return encodeAMF0StrictArray(buf, []any(x))
	case []any:
		return encodeAMF0StrictArray(buf, x)
	case Date:
		buf = append(buf, amfDate)
		ms := float64(x.Time.UnixMilli())
		buf = binary.BigEndian.AppendUint64(buf, math.Float64bits(ms))
		return binary.BigEndian.AppendUint16(buf, uint16(x.Timezone)), nil
	case time.Time:
		return encodeAMF0Value(buf, Date{Time: x})
	case TypedObject:
		buf = append(buf, amfTypedObject)
		buf = appendAMF0ShortString(buf, x.ClassName)
		return encodeAMF0Properties(buf, x.Properties)
	default:
		return nil, fmt.Errorf("amf0: unsupported type %T", v)
	}
}

func appendAMF0ShortString(buf []byte, s string) []byte {
	buf = binary.BigEndian.AppendUint16(buf, uint16(len(s)))
	return append(buf, s...)
}

func encodeAMF0Properties(buf []byte, m map[string]any) ([]byte, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(k) > 0xFFFF {
			return nil, errors.New("amf0: property key too long")
		}
		buf = appendAMF0ShortString(buf, k)
		var err error
		buf, err = encodeAMF0Value(buf, m[k])
		if err != nil {
			return nil, err
		}
	}
	return append(buf, 0x00, 0x00, amfObjectEnd), nil
}

func encodeAMF0StrictArray(buf []byte, arr []any) ([]byte, error) {
	buf = append(buf, amfStrictArray)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(arr)))
	for _, item := range arr {
		var err error
		buf, err = encodeAMF0Value(buf, item)
		if err != nil {
			return nil, err
		}
	}
	return buf, nil
}

// DecodeAMF0All decodes every AMF0 value in data.
func DecodeAMF0All(data []byte) ([]any, error) {
	d := &amf0Decoder{data: data}
	var out []any
	for d.pos < len(d.data) {
		v, err := d.value()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// DecodeAMF0 decodes a single AMF0 value and returns it with the number of bytes consumed.
func DecodeAMF0(data []byte) (any, int, error) {
	d := &amf0Decoder{data: data}
	v, err := d.value()
	if err != nil {
		return nil, d.pos, err
	}
	return v, d.pos, nil
}

type amf0Decoder struct {
	data   []byte
	pos    int
	depth  int
	values int
}

func (d *amf0Decoder) need(n int) error {
	if n < 0 || d.pos+n > len(d.data) {
		return fmt.Errorf("%w: unexpected end of data", ErrAMF0Decode)
	}
	return nil
}

func (d *amf0Decoder) u8() (byte, error) {
	if err := d.need(1); err != nil {
		return 0, err
	}
	b := d.data[d.pos]
	d.pos++
	return b, nil
}

func (d *amf0Decoder) u16() (uint16, error) {
	if err := d.need(2); err != nil {
		return 0, err
	}
	v := binary.BigEndian.Uint16(d.data[d.pos:])
	d.pos += 2
	return v, nil
}

func (d *amf0Decoder) u32() (uint32, error) {
	if err := d.need(4); err != nil {
		return 0, err
	}
	v := binary.BigEndian.Uint32(d.data[d.pos:])
	d.pos += 4
	return v, nil
}

func (d *amf0Decoder) str16() (string, error) {
	n, err := d.u16()
	if err != nil {
		return "", err
	}
	if err := d.need(int(n)); err != nil {
		return "", err
	}
	s := string(d.data[d.pos : d.pos+int(n)])
	d.pos += int(n)
	return s, nil
}

func (d *amf0Decoder) str32() (string, error) {
	n, err := d.u32()
	if err != nil {
		return "", err
	}
	if n > uint32(len(d.data)-d.pos) {
		return "", fmt.Errorf("%w: string length %d exceeds input", ErrAMF0Decode, n)
	}
	s := string(d.data[d.pos : d.pos+int(n)])
	d.pos += int(n)
	return s, nil
}

func (d *amf0Decoder) value() (any, error) {
	d.values++
	if d.values > maxAMFValues {
		return nil, fmt.Errorf("%w: too many values (limit %d)", ErrAMF0Decode, maxAMFValues)
	}
	marker, err := d.u8()
	if err != nil {
		return nil, err
	}
	switch marker {
	case amfNumber:
		if err := d.need(8); err != nil {
			return nil, err
		}
		v := math.Float64frombits(binary.BigEndian.Uint64(d.data[d.pos:]))
		d.pos += 8
		return v, nil
	case amfBoolean:
		b, err := d.u8()
		if err != nil {
			return nil, err
		}
		return b != 0, nil
	case amfString:
		return d.str16()
	case amfObject:
		return d.properties()
	case amfNull:
		return nil, nil
	case amfUndefined:
		return Undefined{}, nil
	case amfReference:
		if _, err := d.u16(); err != nil {
			return nil, err
		}
		return nil, nil
	case amfECMAArray:
		if _, err := d.u32(); err != nil { // advisory count; ignore
			return nil, err
		}
		props, err := d.properties()
		if err != nil {
			return nil, err
		}
		return ECMAArray(props), nil
	case amfStrictArray:
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		// Guard against absurd counts before allocating, and never preallocate
		// more than a small hint: the declared count may be up to one element
		// per remaining input byte, so n could be millions.
		if int64(n) > int64(len(d.data)-d.pos) {
			return nil, fmt.Errorf("%w: array length %d exceeds input", ErrAMF0Decode, n)
		}
		if d.depth >= maxAMFDepth {
			return nil, fmt.Errorf("%w: nesting depth exceeds %d", ErrAMF0Decode, maxAMFDepth)
		}
		capHint := int(n)
		if capHint > maxAMFPrealloc {
			capHint = maxAMFPrealloc
		}
		arr := make(StrictArray, 0, capHint)
		d.depth++
		for i := uint32(0); i < n; i++ {
			v, err := d.value()
			if err != nil {
				d.depth--
				return nil, err
			}
			arr = append(arr, v)
		}
		d.depth--
		return arr, nil
	case amfDate:
		if err := d.need(10); err != nil {
			return nil, err
		}
		ms := math.Float64frombits(binary.BigEndian.Uint64(d.data[d.pos:]))
		tz := int16(binary.BigEndian.Uint16(d.data[d.pos+8:]))
		d.pos += 10
		return Date{Time: time.UnixMilli(int64(ms)).UTC(), Timezone: tz}, nil
	case amfLongString:
		return d.str32()
	case amfUnsupported:
		return nil, nil
	case amfXMLDocument:
		return d.str32()
	case amfTypedObject:
		class, err := d.str16()
		if err != nil {
			return nil, err
		}
		props, err := d.properties()
		if err != nil {
			return nil, err
		}
		return TypedObject{ClassName: class, Properties: map[string]any(props)}, nil
	case amfAVMPlus:
		return nil, fmt.Errorf("%w: AMF3 (AVM+) values are not supported", ErrAMF0Decode)
	case amfObjectEnd:
		return nil, fmt.Errorf("%w: unexpected object-end marker", ErrAMF0Decode)
	default:
		return nil, fmt.Errorf("%w: unknown marker 0x%02x", ErrAMF0Decode, marker)
	}
}

// properties reads key/value pairs until the 0x000009 object-end marker.
func (d *amf0Decoder) properties() (Object, error) {
	if d.depth >= maxAMFDepth {
		return nil, fmt.Errorf("%w: nesting depth exceeds %d", ErrAMF0Decode, maxAMFDepth)
	}
	d.depth++
	defer func() { d.depth-- }()
	obj := Object{}
	for {
		if err := d.need(2); err != nil {
			return nil, err
		}
		if d.data[d.pos] == 0x00 && d.data[d.pos+1] == 0x00 {
			if err := d.need(3); err != nil {
				return nil, err
			}
			if d.data[d.pos+2] != amfObjectEnd {
				return nil, fmt.Errorf("%w: expected object-end marker, got 0x%02x", ErrAMF0Decode, d.data[d.pos+2])
			}
			d.pos += 3
			return obj, nil
		}
		key, err := d.str16()
		if err != nil {
			return nil, err
		}
		val, err := d.value()
		if err != nil {
			return nil, err
		}
		obj[key] = val
	}
}

// AMF0 helper accessors for decoded objects.

// AmfString extracts a string property from an Object/ECMAArray value.
func AmfString(obj any, key string) (string, bool) {
	m := amfMap(obj)
	if m == nil {
		return "", false
	}
	s, ok := m[key].(string)
	return s, ok
}

// AmfNumber extracts a numeric property from an Object/ECMAArray value.
func AmfNumber(obj any, key string) (float64, bool) {
	m := amfMap(obj)
	if m == nil {
		return 0, false
	}
	switch n := m[key].(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	}
	return 0, false
}

func amfMap(v any) map[string]any {
	switch m := v.(type) {
	case Object:
		return map[string]any(m)
	case ECMAArray:
		return map[string]any(m)
	case map[string]any:
		return m
	case TypedObject:
		return m.Properties
	}
	return nil
}
