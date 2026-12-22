// Package flv encodes RTMP hub packets into the FLV container for low-latency
// HTTP-FLV preview playback.
package flv

import (
	"encoding/binary"
	"errors"
	"io"
)

// FLV tag types (identical to the RTMP message type IDs we forward).
const (
	TagAudio  uint8 = 8
	TagVideo  uint8 = 9
	TagScript uint8 = 18
)

const (
	flvHeaderSize = 9
	flvTagHdrSize = 11
)

// Tag is one FLV tag ready to be written to the stream.
type Tag struct {
	Type      uint8
	Timestamp uint32
	Data      []byte
}

// Header returns the 13-byte FLV file header (signature, version 1, flags,
// data offset 9) followed by PreviousTagSize0 = 0.
func Header(hasAudio, hasVideo bool) []byte {
	var flags byte
	if hasAudio {
		flags |= 0x04
	}
	if hasVideo {
		flags |= 0x01
	}
	if flags == 0 {
		flags = 0x05
	}
	h := make([]byte, 0, flvHeaderSize+4)
	h = append(h, 'F', 'L', 'V', 0x01, flags, 0x00, 0x00, 0x00, flvHeaderSize)
	h = append(h, 0x00, 0x00, 0x00, 0x00) // PreviousTagSize0
	return h
}

// AppendTag appends the encoded FLV tag (11-byte header + payload + 4-byte
// PreviousTagSize) to dst and returns the extended slice.
func AppendTag(dst []byte, tag Tag) ([]byte, error) {
	n := len(tag.Data)
	if n > 0xFFFFFF {
		return nil, errors.New("flv: tag payload exceeds 16 MiB")
	}
	dst = append(dst, tag.Type)
	l := uint32(n)
	dst = append(dst, byte(l>>16), byte(l>>8), byte(l))
	ts := tag.Timestamp
	dst = append(dst, byte(ts>>16), byte(ts>>8), byte(ts), byte(ts>>24))
	dst = append(dst, 0x00, 0x00, 0x00) // StreamID
	dst = append(dst, tag.Data...)
	dst = binary.BigEndian.AppendUint32(dst, uint32(n+flvTagHdrSize))
	return dst, nil
}

// EncodeTag returns the encoded FLV tag bytes.
func EncodeTag(tag Tag) ([]byte, error) {
	return AppendTag(make([]byte, 0, flvTagHdrSize+len(tag.Data)+4), tag)
}

// WriteTag writes one FLV tag to w.
func WriteTag(w io.Writer, tag Tag) error {
	buf, err := EncodeTag(tag)
	if err != nil {
		return err
	}
	_, err = w.Write(buf)
	return err
}
