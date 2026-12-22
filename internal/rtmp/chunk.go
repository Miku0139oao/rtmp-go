package rtmp

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
)

// RTMP message type IDs.
const (
	msgSetChunkSize     uint8 = 1
	msgAbort            uint8 = 2
	msgAck              uint8 = 3
	msgUserControl      uint8 = 4
	msgWindowAckSize    uint8 = 5
	msgSetPeerBandwidth uint8 = 6
	msgAudio            uint8 = 8
	msgVideo            uint8 = 9
	msgDataAMF3         uint8 = 15
	msgSharedObjectAMF3 uint8 = 16
	msgCommandAMF3      uint8 = 17
	msgDataAMF0         uint8 = 18
	msgSharedObjectAMF0 uint8 = 19
	msgCommandAMF0      uint8 = 20
	msgAggregate        uint8 = 22
)

// Exported message types for packages that consume hub packets (e.g. HTTP-FLV).
const (
	MsgAudio    = msgAudio
	MsgVideo    = msgVideo
	MsgDataAMF0 = msgDataAMF0
)

// User Control event types.
const (
	ucStreamBegin      uint16 = 0
	ucStreamEOF        uint16 = 1
	ucStreamDry        uint16 = 2
	ucSetBufferLength  uint16 = 3
	ucStreamIsRecorded uint16 = 4
	ucPingRequest      uint16 = 6
	ucPingResponse     uint16 = 7
)

const (
	defaultChunkSize  uint32 = 128
	maxChunkSize      uint32 = 1 << 24  // 16 MiB, plenty for any encoder
	maxRTMPMessageLen        = 0xFFFFFF // 24-bit length field
	maxChunkStreamID  uint32 = 65599

	// maxInboundMessageSize sits below the 24-bit length-field ceiling so an
	// oversized declared length is actually rejected before any payload arrives.
	maxInboundMessageSize uint32 = 8 << 20
	// maxChunkStreams bounds the per-connection chunk-stream state table.
	maxChunkStreams = 64
	// maxChunkAllocStep bounds how many bytes a single read step may add to a
	// reassembly buffer, so declared lengths never cause eager large allocations.
	maxChunkAllocStep uint32 = 64 * 1024
	// chunkReadBufferSize is the buffered-reader size per connection.
	chunkReadBufferSize = 8 * 1024
)

// Chunk stream IDs we use for outgoing messages.
const (
	csidControl uint32 = 2
	csidCommand uint32 = 3
	csidAudio   uint32 = 4
	csidData    uint32 = 5
	csidVideo   uint32 = 6
)

// Message is a complete RTMP message reassembled from chunks.
type Message struct {
	ChunkStreamID uint32
	TypeID        uint8
	MsgStreamID   uint32
	Timestamp     uint32
	Payload       []byte
}

type chunkStreamState struct {
	initialized    bool
	lastFmt        uint8
	extended       bool
	timestamp      uint32
	timestampDelta uint32
	length         uint32
	typeID         uint8
	msgStreamID    uint32
	buf            []byte
	got            uint32
	active         bool
}

// ChunkReader reassembles RTMP messages from an io.Reader.
type ChunkReader struct {
	r              *bufio.Reader
	chunkSize      uint32
	streams        map[uint32]*chunkStreamState
	maxMessageSize uint32
}

// NewChunkReader creates a ChunkReader with the RTMP default chunk size (128).
func NewChunkReader(r io.Reader) *ChunkReader {
	return &ChunkReader{
		r:              bufio.NewReaderSize(r, chunkReadBufferSize),
		chunkSize:      defaultChunkSize,
		streams:        make(map[uint32]*chunkStreamState),
		maxMessageSize: maxInboundMessageSize,
	}
}

// SetChunkSize overrides the inbound chunk size (mainly for tests).
func (cr *ChunkReader) SetChunkSize(size uint32) {
	if size > 0 && size <= maxChunkSize {
		cr.chunkSize = size
	}
}

func (cr *ChunkReader) readBasicHeader() (fmtType uint8, csid uint32, err error) {
	b0, err := cr.r.ReadByte()
	if err != nil {
		return 0, 0, err
	}
	fmtType = b0 >> 6
	csid = uint32(b0 & 0x3f)
	switch csid {
	case 0:
		b1, err := cr.r.ReadByte()
		if err != nil {
			return 0, 0, err
		}
		csid = 64 + uint32(b1)
	case 1:
		var h [2]byte
		if _, err := io.ReadFull(cr.r, h[:]); err != nil {
			return 0, 0, err
		}
		csid = 64 + uint32(h[0]) + uint32(h[1])*256
	}
	return fmtType, csid, nil
}

// ReadMessage reads and reassembles the next non-protocol RTMP message.
// Set Chunk Size and Abort messages are applied internally and not returned.
func (cr *ChunkReader) ReadMessage() (*Message, error) {
	for {
		msg, err := cr.readChunk()
		if err != nil {
			return nil, err
		}
		if msg == nil {
			continue // protocol message consumed internally
		}
		return msg, nil
	}
}

func (cr *ChunkReader) readChunk() (*Message, error) {
	fmtType, csid, err := cr.readBasicHeader()
	if err != nil {
		return nil, err
	}
	st := cr.streams[csid]
	if st == nil {
		if len(cr.streams) >= maxChunkStreams {
			return nil, fmt.Errorf("rtmp: too many chunk streams (limit %d)", maxChunkStreams)
		}
		st = &chunkStreamState{}
		cr.streams[csid] = st
	}

	switch fmtType {
	case 0:
		var h [11]byte
		if _, err := io.ReadFull(cr.r, h[:]); err != nil {
			return nil, err
		}
		ts := uint32(h[0])<<16 | uint32(h[1])<<8 | uint32(h[2])
		length := uint32(h[3])<<16 | uint32(h[4])<<8 | uint32(h[5])
		ext := ts == 0xFFFFFF
		if ext {
			var e [4]byte
			if _, err := io.ReadFull(cr.r, e[:]); err != nil {
				return nil, err
			}
			ts = binary.BigEndian.Uint32(e[:])
		}
		if length > cr.maxMessageSize {
			return nil, fmt.Errorf("rtmp: message length %d exceeds limit", length)
		}
		st.timestamp = ts
		st.timestampDelta = 0
		st.extended = ext
		st.lastFmt = 0
		st.length = length
		st.typeID = h[6]
		st.msgStreamID = binary.LittleEndian.Uint32(h[7:11])
		st.buf = nil
		st.got = 0
		st.active = true
		st.initialized = true

	case 1:
		if !st.initialized {
			return nil, errors.New("rtmp: chunk fmt1 without previous header")
		}
		var h [7]byte
		if _, err := io.ReadFull(cr.r, h[:]); err != nil {
			return nil, err
		}
		delta := uint32(h[0])<<16 | uint32(h[1])<<8 | uint32(h[2])
		length := uint32(h[3])<<16 | uint32(h[4])<<8 | uint32(h[5])
		ext := delta == 0xFFFFFF
		if ext {
			var e [4]byte
			if _, err := io.ReadFull(cr.r, e[:]); err != nil {
				return nil, err
			}
			delta = binary.BigEndian.Uint32(e[:])
		}
		if length > cr.maxMessageSize {
			return nil, fmt.Errorf("rtmp: message length %d exceeds limit", length)
		}
		st.timestampDelta = delta
		st.timestamp += delta
		st.extended = ext
		st.lastFmt = 1
		st.length = length
		st.typeID = h[6]
		st.buf = nil
		st.got = 0
		st.active = true

	case 2:
		if !st.initialized {
			return nil, errors.New("rtmp: chunk fmt2 without previous header")
		}
		var h [3]byte
		if _, err := io.ReadFull(cr.r, h[:]); err != nil {
			return nil, err
		}
		delta := uint32(h[0])<<16 | uint32(h[1])<<8 | uint32(h[2])
		ext := delta == 0xFFFFFF
		if ext {
			var e [4]byte
			if _, err := io.ReadFull(cr.r, e[:]); err != nil {
				return nil, err
			}
			delta = binary.BigEndian.Uint32(e[:])
		}
		st.timestampDelta = delta
		st.timestamp += delta
		st.extended = ext
		st.lastFmt = 2
		st.buf = nil
		st.got = 0
		st.active = true

	case 3:
		if !st.initialized {
			return nil, errors.New("rtmp: chunk fmt3 without previous header")
		}
		if st.active {
			// Continuation of the in-progress message.
			if st.extended {
				var e [4]byte
				if _, err := io.ReadFull(cr.r, e[:]); err != nil {
					return nil, err
				}
			}
		} else {
			// A new message reusing the previous header.
			if st.extended {
				var e [4]byte
				if _, err := io.ReadFull(cr.r, e[:]); err != nil {
					return nil, err
				}
				v := binary.BigEndian.Uint32(e[:])
				if st.lastFmt == 0 {
					st.timestamp = v
				} else {
					st.timestampDelta = v
					st.timestamp += v
				}
			} else {
				st.timestamp += st.timestampDelta
			}
			st.buf = nil
			st.got = 0
			st.active = true
		}
	}

	remaining := st.length - st.got
	chunkLen := cr.chunkSize
	if chunkLen > remaining {
		chunkLen = remaining
	}
	// Read the chunk payload in bounded steps, growing the reassembly buffer
	// only as bytes actually arrive. A declared length therefore never pins
	// memory before the peer has sent the data.
	for readLeft := chunkLen; readLeft > 0; {
		step := readLeft
		if step > maxChunkAllocStep {
			step = maxChunkAllocStep
		}
		need := st.got + step
		if uint32(cap(st.buf)) < need {
			newCap := uint32(cap(st.buf)) * 2
			if newCap < need {
				newCap = need
			}
			if newCap > st.length {
				newCap = st.length
			}
			nb := make([]byte, need, newCap)
			copy(nb, st.buf[:st.got])
			st.buf = nb
		} else {
			st.buf = st.buf[:need]
		}
		if _, err := io.ReadFull(cr.r, st.buf[st.got:need]); err != nil {
			return nil, err
		}
		st.got = need
		readLeft -= step
	}
	if st.got < st.length {
		return nil, nil // need more chunks
	}

	st.active = false
	msg := &Message{
		ChunkStreamID: csid,
		TypeID:        st.typeID,
		MsgStreamID:   st.msgStreamID,
		Timestamp:     st.timestamp,
		Payload:       st.buf,
	}
	st.buf = nil

	switch msg.TypeID {
	case msgSetChunkSize:
		if len(msg.Payload) < 4 {
			return nil, errors.New("rtmp: short Set Chunk Size")
		}
		size := binary.BigEndian.Uint32(msg.Payload[:4]) & 0x7fffffff
		if size == 0 {
			return nil, errors.New("rtmp: zero chunk size")
		}
		if size > maxChunkSize {
			return nil, fmt.Errorf("rtmp: chunk size %d exceeds limit", size)
		}
		cr.chunkSize = size
		return nil, nil
	case msgAbort:
		if len(msg.Payload) >= 4 {
			abortID := binary.BigEndian.Uint32(msg.Payload[:4])
			if s := cr.streams[abortID]; s != nil {
				s.active = false
				s.buf = nil
				s.got = 0
			}
		}
		return nil, nil
	}
	return msg, nil
}

// ChunkWriter serialises RTMP messages into chunks.
type ChunkWriter struct {
	mu        sync.Mutex
	w         io.Writer
	chunkSize uint32
}

// NewChunkWriter creates a ChunkWriter with the RTMP default chunk size (128).
func NewChunkWriter(w io.Writer) *ChunkWriter {
	return &ChunkWriter{w: w, chunkSize: defaultChunkSize}
}

// SetChunkSize updates the outbound chunk size without sending a protocol message.
func (cw *ChunkWriter) SetChunkSize(size uint32) {
	if size == 0 || size > maxChunkSize {
		return
	}
	cw.mu.Lock()
	cw.chunkSize = size
	cw.mu.Unlock()
}

// WriteSetChunkSize sends a Set Chunk Size protocol message and switches the
// outbound chunk size.
func (cw *ChunkWriter) WriteSetChunkSize(size uint32) error {
	if size == 0 || size > maxChunkSize {
		return fmt.Errorf("rtmp: invalid chunk size %d", size)
	}
	payload := make([]byte, 4)
	binary.BigEndian.PutUint32(payload, size)
	cw.mu.Lock()
	defer cw.mu.Unlock()
	if err := cw.writeLocked(csidControl, msgSetChunkSize, 0, 0, payload); err != nil {
		return err
	}
	cw.chunkSize = size
	return nil
}

// WriteMessage writes a complete message, splitting it into chunks as needed.
func (cw *ChunkWriter) WriteMessage(csid uint32, typeID uint8, msgStreamID uint32, timestamp uint32, payload []byte) error {
	if csid == 0 || csid > maxChunkStreamID {
		return fmt.Errorf("rtmp: invalid chunk stream id %d", csid)
	}
	if len(payload) > maxRTMPMessageLen {
		return fmt.Errorf("rtmp: payload too large (%d bytes)", len(payload))
	}
	cw.mu.Lock()
	defer cw.mu.Unlock()
	return cw.writeLocked(csid, typeID, msgStreamID, timestamp, payload)
}

func (cw *ChunkWriter) writeLocked(csid uint32, typeID uint8, msgStreamID uint32, timestamp uint32, payload []byte) error {
	chunkSize := cw.chunkSize
	if chunkSize == 0 {
		chunkSize = defaultChunkSize
	}
	ext := timestamp >= 0xFFFFFF
	capHint := 16 + len(payload) + 8 + (len(payload)/int(chunkSize)+1)*8
	buf := make([]byte, 0, capHint)

	// First chunk header (fmt 0).
	buf = appendBasicHeader(buf, 0, csid)
	if ext {
		buf = append(buf, 0xFF, 0xFF, 0xFF)
	} else {
		buf = append(buf, byte(timestamp>>16), byte(timestamp>>8), byte(timestamp))
	}
	n := uint32(len(payload))
	buf = append(buf, byte(n>>16), byte(n>>8), byte(n))
	buf = append(buf, typeID)
	buf = binary.LittleEndian.AppendUint32(buf, msgStreamID)
	if ext {
		buf = binary.BigEndian.AppendUint32(buf, timestamp)
	}

	off := 0
	first := int(chunkSize)
	if first > len(payload) {
		first = len(payload)
	}
	buf = append(buf, payload[:first]...)
	off = first
	for off < len(payload) {
		buf = appendBasicHeader(buf, 3, csid)
		if ext {
			buf = binary.BigEndian.AppendUint32(buf, timestamp)
		}
		end := off + int(chunkSize)
		if end > len(payload) {
			end = len(payload)
		}
		buf = append(buf, payload[off:end]...)
		off = end
	}

	if cw.w == nil {
		return errors.New("rtmp: nil writer")
	}
	_, err := cw.w.Write(buf)
	return err
}

func appendBasicHeader(buf []byte, fmtType uint8, csid uint32) []byte {
	switch {
	case csid < 64:
		return append(buf, fmtType<<6|byte(csid))
	case csid < 320:
		return append(buf, fmtType<<6, byte(csid-64))
	default:
		v := csid - 64
		return append(buf, fmtType<<6|1, byte(v%256), byte(v/256))
	}
}

// Payload builders for protocol control messages.

func be32(v uint32) []byte {
	return binary.BigEndian.AppendUint32(nil, v)
}

func windowAckSizePayload(size uint32) []byte { return be32(size) }

func setPeerBandwidthPayload(size uint32, limitType byte) []byte {
	return append(be32(size), limitType)
}

func ackPayload(seq uint32) []byte { return be32(seq) }

func userControlPayload(event uint16, args ...uint32) []byte {
	b := make([]byte, 2, 2+4*len(args))
	binary.BigEndian.PutUint16(b, event)
	for _, a := range args {
		b = binary.BigEndian.AppendUint32(b, a)
	}
	return b
}
