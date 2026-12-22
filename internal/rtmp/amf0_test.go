package rtmp

import (
	"bytes"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAMF0RoundTrip(t *testing.T) {
	cases := []struct {
		name string
		vals []any
	}{
		{"number", []any{float64(0), float64(1.5), float64(-42), float64(3.141592653589793)}},
		{"bool-null", []any{true, false, nil, Undefined{}}},
		{"strings", []any{"", "hello", "中文測試", strings.Repeat("x", 70000)}},
		{"object", []any{Object{"app": "live", "n": float64(1), "nested": Object{"ok": true}, "none": nil}}},
		{"ecma", []any{ECMAArray{"width": float64(1920), "height": float64(1080), "encoder": "OBS"}}},
		{"strict-array", []any{StrictArray{"a", float64(2), true, nil}}},
		{"typed", []any{TypedObject{ClassName: "Point", Properties: map[string]any{"x": float64(1)}}}},
		{"date", []any{Date{Time: time.UnixMilli(1700000000000).UTC(), Timezone: 0}}},
		{"command", []any{"connect", float64(1), Object{"app": "live", "tcUrl": "rtmp://example.com/live"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := EncodeAMF0(tc.vals...)
			if err != nil {
				t.Fatalf("EncodeAMF0: %v", err)
			}
			got, err := DecodeAMF0All(raw)
			if err != nil {
				t.Fatalf("DecodeAMF0All: %v", err)
			}
			if len(got) != len(tc.vals) {
				t.Fatalf("decoded %d values, want %d", len(got), len(tc.vals))
			}
			for i := range tc.vals {
				want := normalizeAMF(tc.vals[i])
				have := normalizeAMF(got[i])
				if !reflect.DeepEqual(have, want) {
					t.Fatalf("value %d mismatch:\n got: %#v\nwant: %#v", i, have, want)
				}
			}
		})
	}
}

func normalizeAMF(v any) any {
	switch x := v.(type) {
	case TypedObject:
		return TypedObject{ClassName: x.ClassName, Properties: x.Properties}
	case map[string]any:
		return Object(x)
	case []any:
		return StrictArray(x)
	case Date:
		return Date{Time: x.Time.UTC().Truncate(time.Millisecond), Timezone: x.Timezone}
	case time.Time:
		return Date{Time: x.UTC().Truncate(time.Millisecond)}
	}
	return v
}

func TestAMF0WireFormat(t *testing.T) {
	raw, err := EncodeAMF0("abc", float64(1), true, nil, Undefined{})
	if err != nil {
		t.Fatalf("EncodeAMF0: %v", err)
	}
	wantPrefix := []byte{
		0x02, 0x00, 0x03, 'a', 'b', 'c',
		0x00, 0x3f, 0xf0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x01, 0x01,
		0x05,
		0x06,
	}
	if !bytes.HasPrefix(raw, wantPrefix) {
		t.Fatalf("wire bytes = % x, want prefix % x", raw, wantPrefix)
	}

	// Object ends with 00 00 09.
	objRaw, err := EncodeAMF0(Object{"app": "live"})
	if err != nil {
		t.Fatalf("EncodeAMF0 object: %v", err)
	}
	wantObj := []byte{0x03, 0x00, 0x03, 'a', 'p', 'p', 0x02, 0x00, 0x04, 'l', 'i', 'v', 'e', 0x00, 0x00, 0x09}
	if !bytes.Equal(objRaw, wantObj) {
		t.Fatalf("object bytes = % x, want % x", objRaw, wantObj)
	}
}

func TestAMF0DecodeManualAndErrors(t *testing.T) {
	// Number 1.5, then a boolean.
	data := []byte{0x00, 0x3f, 0xf8, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x01}
	v, n, err := DecodeAMF0(data)
	if err != nil {
		t.Fatalf("DecodeAMF0: %v", err)
	}
	if f, ok := v.(float64); !ok || math.Abs(f-1.5) > 1e-12 || n != 9 {
		t.Fatalf("got %v (n=%d, err=%v), want 1.5 (n=9)", v, n, err)
	}

	bad := [][]byte{
		{amfNumber, 0x00, 0x01},                             // truncated number
		{amfString, 0x00, 0x05, 'a'},                        // truncated string
		{amfObject, 0x00, 0x01, 'a', 0x02, 0x00, 0x01, 'b'}, // object missing end marker
		{0x7F},                                   // unknown marker
		{amfAVMPlus, 0x00},                       // AMF3 not supported
		{amfStrictArray, 0x7f, 0xff, 0xff, 0xff}, // absurd array length
		{amfObjectEnd},                           // stray end marker
	}
	for i, b := range bad {
		if _, err := DecodeAMF0All(b); err == nil {
			t.Errorf("case %d (% x): expected error", i, b)
		}
	}
	var target error = ErrAMF0Decode
	if !errors.Is(mustFail(t, bad[1]), target) {
		t.Errorf("decode errors should wrap ErrAMF0Decode")
	}
}

func mustFail(t *testing.T, data []byte) error {
	t.Helper()
	_, err := DecodeAMF0All(data)
	if err == nil {
		t.Fatal("expected error")
	}
	return err
}

func TestAMF0ObjectHelpers(t *testing.T) {
	obj := Object{"app": "live", "port": float64(1935)}
	if s, ok := AmfString(obj, "app"); !ok || s != "live" {
		t.Fatalf("AmfString = %q, %v", s, ok)
	}
	if n, ok := AmfNumber(obj, "port"); !ok || n != 1935 {
		t.Fatalf("AmfNumber = %v, %v", n, ok)
	}
	if _, ok := AmfString(obj, "missing"); ok {
		t.Fatal("missing key should not be found")
	}
	ecma := ECMAArray{"width": float64(1920)}
	if n, ok := AmfNumber(ecma, "width"); !ok || n != 1920 {
		t.Fatalf("AmfNumber(ECMAArray) = %v, %v", n, ok)
	}
}
