package rtmp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func TestChunkRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	cw := NewChunkWriter(&buf)
	if err := cw.WriteSetChunkSize(256); err != nil {
		t.Fatalf("WriteSetChunkSize: %v", err)
	}

	type outMsg struct {
		csid   uint32
		typeID uint8
		msid   uint32
		ts     uint32
		data   []byte
	}
	msgs := []outMsg{
		{csidCommand, msgCommandAMF0, 0, 0, []byte("small command")},
		{csidAudio, msgAudio, 1, 40, bytes.Repeat([]byte{0xAB}, 1000)},        // spans multiple 256-byte chunks
		{csidVideo, msgVideo, 1, 0x01234567, bytes.Repeat([]byte{0xCD}, 700)}, // extended timestamp
		{csidVideo, msgVideo, 1, 0x01234568, bytes.Repeat([]byte{0xEF}, 256)}, // exact chunk multiple
		{csidData, msgDataAMF0, 1, 123, nil},                                  // empty payload
		{csidAudio, msgAudio, 1, 0xFFFFFF, bytes.Repeat([]byte{0x11}, 300)},   // extended boundary
	}
	for _, m := range msgs {
		if err := cw.WriteMessage(m.csid, m.typeID, m.msid, m.ts, m.data); err != nil {
			t.Fatalf("WriteMessage(%d bytes): %v", len(m.data), err)
		}
	}

	cr := NewChunkReader(&buf)
	for i, want := range msgs {
		got, err := cr.ReadMessage()
		if err != nil {
			t.Fatalf("msg %d: ReadMessage: %v", i, err)
		}
		if got.ChunkStreamID != want.csid || got.TypeID != want.typeID || got.MsgStreamID != want.msid || got.Timestamp != want.ts {
			t.Fatalf("msg %d header = %+v, want %+v", i, *got, want)
		}
		if !bytes.Equal(got.Payload, want.data) {
			t.Fatalf("msg %d payload mismatch (%d vs %d bytes)", i, len(got.Payload), len(want.data))
		}
	}
	if _, err := cr.ReadMessage(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF after messages, got %v", err)
	}
	if cr.chunkSize != 256 {
		t.Fatalf("reader chunk size = %d, want 256", cr.chunkSize)
	}
}

// buildRawChunks manually assembles fmt0/fmt1/fmt2/fmt3 chunks to test the reader's
// header-compression and fmt3 continuation handling with a 128-byte chunk size.
func TestChunkReaderHeaderCompression(t *testing.T) {
	var b bytes.Buffer
	// fmt0, csid 4, ts 1000, len 5, type 8, msid 1, payload "hello"
	b.WriteByte(0x04)
	b.Write([]byte{0x00, 0x03, 0xE8, 0x00, 0x00, 0x05, 8, 1, 0, 0, 0})
	b.WriteString("hello")
	// fmt1, csid 4, delta 20, len 3, type 8, payload "abc"
	b.WriteByte(0x40 | 4)
	b.Write([]byte{0x00, 0x00, 20, 0x00, 0x00, 3, 8})
	b.WriteString("abc")
	// fmt2, csid 4, delta 30, payload "def" (same len/type)
	b.WriteByte(0x80 | 4)
	b.Write([]byte{0x00, 0x00, 30})
	b.WriteString("def")
	// fmt3, csid 4 (new message, delta reused = 30), payload "ghi"
	b.WriteByte(0xC0 | 4)
	b.WriteString("ghi")

	cr := NewChunkReader(&b)
	want := []struct {
		ts   uint32
		data string
	}{{1000, "hello"}, {1020, "abc"}, {1050, "def"}, {1080, "ghi"}}
	for i, w := range want {
		msg, err := cr.ReadMessage()
		if err != nil {
			t.Fatalf("msg %d: %v", i, err)
		}
		if msg.Timestamp != w.ts || string(msg.Payload) != w.data || msg.TypeID != 8 || msg.MsgStreamID != 1 {
			t.Fatalf("msg %d = ts:%d payload:%q type:%d msid:%d, want ts:%d payload:%q", i, msg.Timestamp, msg.Payload, msg.TypeID, msg.MsgStreamID, w.ts, w.data)
		}
	}
}

func TestChunkReaderFmt3ContinuationAndInterleaving(t *testing.T) {
	var b bytes.Buffer
	// Message A on csid 4: fmt0, ts 500, len 300, type 9, msid 1. First 128 bytes...
	payloadA := bytes.Repeat([]byte{'A'}, 300)
	b.WriteByte(0x04)
	b.Write([]byte{0x00, 0x01, 0xF4, 0x00, 0x01, 0x2C, 9, 1, 0, 0, 0})
	b.Write(payloadA[:128])
	// Interleave a complete small message B on csid 5 (fmt0, ts 600, len 2, type 8).
	b.WriteByte(0x05)
	b.Write([]byte{0x00, 0x02, 0x58, 0x00, 0x00, 0x02, 8, 1, 0, 0, 0})
	b.WriteString("BB")
	// Continue A: fmt3 (128 bytes), then fmt3 (44 bytes).
	b.WriteByte(0xC0 | 4)
	b.Write(payloadA[128:256])
	b.WriteByte(0xC0 | 4)
	b.Write(payloadA[256:])

	cr := NewChunkReader(&b)
	m1, err := cr.ReadMessage()
	if err != nil || m1.TypeID != 8 || string(m1.Payload) != "BB" {
		t.Fatalf("first message = %+v, %v; want BB audio", m1, err)
	}
	m2, err := cr.ReadMessage()
	if err != nil {
		t.Fatalf("second message: %v", err)
	}
	if m2.TypeID != 9 || m2.Timestamp != 500 || !bytes.Equal(m2.Payload, payloadA) {
		t.Fatalf("second message mismatch: type=%d ts=%d len=%d", m2.TypeID, m2.Timestamp, len(m2.Payload))
	}
}

func TestChunkReaderRejectsBadProtocol(t *testing.T) {
	// fmt0 header claiming length > maxMessageSize (16MiB+).
	var b bytes.Buffer
	b.WriteByte(0x03)
	length := uint32(17 << 20)
	b.Write([]byte{0, 0, 0, byte(length >> 16), byte(length >> 8), byte(length), 9, 1, 0, 0, 0})
	cr := NewChunkReader(&b)
	if _, err := cr.ReadMessage(); err == nil {
		t.Fatal("expected error for oversized message")
	}

	// Set Chunk Size 0 is invalid.
	var s bytes.Buffer
	s.WriteByte(0x02)
	s.Write([]byte{0, 0, 0, 0, 0, 4, msgSetChunkSize, 0, 0, 0, 0})
	s.Write([]byte{0, 0, 0, 0})
	cr2 := NewChunkReader(&s)
	if _, err := cr2.ReadMessage(); err == nil {
		t.Fatal("expected error for zero chunk size")
	}

	// fmt1 without a previous header.
	var f bytes.Buffer
	f.WriteByte(0x40 | 4)
	f.Write([]byte{0, 0, 10, 0, 0, 1, 8})
	f.WriteByte('x')
	cr3 := NewChunkReader(&f)
	if _, err := cr3.ReadMessage(); err == nil {
		t.Fatal("expected error for fmt1 without previous header")
	}
}

func TestChunkReaderLimits(t *testing.T) {
	// A declared length above maxInboundMessageSize is rejected from the header
	// alone, before any payload bytes are read or allocated.
	var b bytes.Buffer
	b.WriteByte(0x04)
	length := maxInboundMessageSize + 1
	b.Write([]byte{0, 0, 0, byte(length >> 16), byte(length >> 8), byte(length), 9, 1, 0, 0, 0})
	if _, err := NewChunkReader(&b).ReadMessage(); err == nil {
		t.Fatal("expected error for message length above maxInboundMessageSize")
	}

	// Distinct chunk stream IDs are bounded; the table cannot grow without limit.
	var many bytes.Buffer
	for csid := uint32(3); csid < 3+maxChunkStreams+1; csid++ {
		many.Write(appendBasicHeader(nil, 0, csid))
		many.Write([]byte{0, 0, 10, 0, 0, 1, 8, 1, 0, 0, 0})
		many.WriteByte('x')
	}
	cr := NewChunkReader(&many)
	for i := 0; i < maxChunkStreams; i++ {
		if _, err := cr.ReadMessage(); err != nil {
			t.Fatalf("chunk stream %d: %v", i, err)
		}
	}
	if _, err := cr.ReadMessage(); err == nil {
		t.Fatal("expected error for more than maxChunkStreams distinct chunk streams")
	}

	// A large declared length followed by a short payload must not preallocate
	// the full length; the reassembly buffer grows only with bytes received.
	var big bytes.Buffer
	big.WriteByte(0x04)
	declared := uint32(4 << 20)
	big.Write([]byte{0, 0, 0, byte(declared >> 16), byte(declared >> 8), byte(declared), 9, 1, 0, 0, 0})
	big.Write(bytes.Repeat([]byte{0xAA}, 128))
	cr3 := NewChunkReader(&big)
	if _, err := cr3.ReadMessage(); err == nil {
		t.Fatal("expected error for truncated large message")
	}
	if st := cr3.streams[4]; st == nil || cap(st.buf) > 4096 {
		t.Fatalf("declared length preallocated too much: st=%+v", st)
	}
}

func TestChunkWriterBasicHeaderEncoding(t *testing.T) {
	cases := []struct {
		csid uint32
		want []byte
	}{
		{3, []byte{3}},
		{63, []byte{63}},
		{64, []byte{0, 0}},
		{319, []byte{0, 255}},
		{320, []byte{1, 0, 1}},
		{65599, []byte{1, 255, 255}},
	}
	for _, tc := range cases {
		got := appendBasicHeader(nil, 0, tc.csid)
		if !bytes.Equal(got, tc.want) {
			t.Errorf("csid %d -> % x, want % x", tc.csid, got, tc.want)
		}
	}
}

var _ = binary.BigEndian
