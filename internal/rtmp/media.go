package rtmp

import "fmt"

// Codec names surfaced to the API/UI.
const (
	CodecH264 = "H.264"
	CodecH265 = "H.265"
	CodecAV1  = "AV1"
	CodecVP9  = "VP9"
	CodecAAC  = "AAC"
)

// Enhanced RTMP packet types (low nibble of the first video tag byte when the
// high bit is set).
const (
	enhPacketSequenceStart        = 0
	enhPacketCodedFrames          = 1
	enhPacketSequenceEnd          = 2
	enhPacketCodedFramesX         = 3
	enhPacketMetadata             = 4
	enhPacketMPEG2TSSequenceStart = 5
)

// enhancedFourCCList returns the Enhanced RTMP video FourCCs rtmp-go relays
// byte-for-byte. It is advertised in connect (client) and connect _result
// (server) so Enhanced RTMP publishers and targets can negotiate.
func enhancedFourCCList() StrictArray {
	return StrictArray{"avc1", "hvc1", "hev1", "av01", "vp09"}
}

// VideoPacketInfo describes the header of an RTMP video message.
type VideoPacketInfo struct {
	IsSeqHeader bool
	IsKeyFrame  bool
	// Codec is the display name ("H.264", "H.265", "AV1", "VP9").
	Codec string
	// FourCC is the Enhanced RTMP FourCC when the packet uses the enhanced
	// header, empty for legacy FLV video tags.
	FourCC string
}

// UnsupportedVideoCodecError reports a video packet rtmp-go cannot relay. The
// ingest handler logs it and closes the publisher instead of forwarding
// undecodable packets to relays, HTTP-FLV viewers or recordings.
type UnsupportedVideoCodecError struct {
	Codec  string
	Reason string
}

func (e *UnsupportedVideoCodecError) Error() string {
	return fmt.Sprintf("unsupported video codec %s: %s (supported: H.264/AVC legacy id 7, HEVC legacy id 12, and Enhanced RTMP FourCC avc1, hvc1, hev1, av01, vp09)", e.Codec, e.Reason)
}

var legacyVideoCodecNames = map[byte]string{
	1:  "JPEG",
	2:  "Sorenson H.263",
	3:  "Screen video",
	4:  "VP6",
	5:  "VP6 with alpha",
	6:  "Screen video v2",
	7:  CodecH264,
	12: CodecH265,
}

// parseVideoPacket inspects an RTMP video message payload. It supports legacy
// FLV video tags (AVC=7, HEVC=12) and Enhanced RTMP FourCC packets (avc1,
// hvc1, hev1, av01, vp09). Unknown FourCCs and unsupported legacy codecs
// return a readable *UnsupportedVideoCodecError; malformed or truncated
// headers return a descriptive format error. It never panics on short
// payloads.
func parseVideoPacket(payload []byte) (VideoPacketInfo, error) {
	var info VideoPacketInfo
	if len(payload) == 0 {
		return info, fmt.Errorf("malformed video packet: empty payload")
	}
	b0 := payload[0]
	// Enhanced RTMP: high bit of the first byte set, FourCC follows.
	if b0&0x80 != 0 {
		frameType := (b0 >> 4) & 0x07
		packetType := b0 & 0x0F
		if len(payload) < 5 {
			return info, fmt.Errorf("malformed Enhanced RTMP video packet: missing FourCC (payload is %d byte(s))", len(payload))
		}
		if frameType < 1 || frameType > 5 {
			return info, fmt.Errorf("malformed Enhanced RTMP video packet: invalid frame type %d", frameType)
		}
		if packetType > enhPacketMPEG2TSSequenceStart {
			return info, fmt.Errorf("malformed Enhanced RTMP video packet: unsupported packet type %d", packetType)
		}
		fourCC := string(payload[1:5])
		info.FourCC = fourCC
		switch fourCC {
		case "avc1":
			info.Codec = CodecH264
		case "hvc1", "hev1":
			info.Codec = CodecH265
		case "av01":
			info.Codec = CodecAV1
		case "vp09":
			info.Codec = CodecVP9
		default:
			// %q escapes control and invalid bytes exactly once, so the log
			// line stays single-line and unambiguous.
			return info, &UnsupportedVideoCodecError{
				Codec:  fmt.Sprintf("Enhanced RTMP FourCC %q", fourCC),
				Reason: "FourCC is not supported",
			}
		}
		minLen := 5
		switch packetType {
		case enhPacketSequenceStart, enhPacketCodedFramesX, enhPacketMetadata, enhPacketMPEG2TSSequenceStart:
			minLen = 6 // header + FourCC + at least one payload byte
		case enhPacketCodedFrames:
			minLen = 9 // header + FourCC + 3-byte composition time + frame data
		case enhPacketSequenceEnd:
			minLen = 5
		}
		if len(payload) < minLen {
			return info, fmt.Errorf("malformed Enhanced RTMP video packet %s (packet type %d): need at least %d bytes, got %d", fourCC, packetType, minLen, len(payload))
		}
		info.IsSeqHeader = packetType == enhPacketSequenceStart
		info.IsKeyFrame = frameType == 1 && (packetType == enhPacketCodedFrames || packetType == enhPacketCodedFramesX)
		return info, nil
	}

	frameType := b0 >> 4
	codecID := b0 & 0x0F
	if frameType < 1 || frameType > 5 {
		return info, fmt.Errorf("malformed legacy video packet: invalid frame type %d", frameType)
	}
	switch codecID {
	case 7, 12:
		if len(payload) < 2 {
			return info, fmt.Errorf("malformed legacy video packet: missing AVCPacketType")
		}
		legacyPacketType := payload[1]
		if legacyPacketType > 2 {
			return info, fmt.Errorf("malformed legacy video packet: invalid AVCPacketType %d", legacyPacketType)
		}
		if legacyPacketType == 1 && len(payload) < 5 {
			return info, fmt.Errorf("malformed legacy video packet: truncated composition time (payload is %d byte(s))", len(payload))
		}
		if codecID == 7 {
			info.Codec = CodecH264
		} else {
			info.Codec = CodecH265
		}
		info.IsSeqHeader = legacyPacketType == 0
		info.IsKeyFrame = frameType == 1 && legacyPacketType == 1
	default:
		name := legacyVideoCodecNames[codecID]
		if name == "" {
			name = fmt.Sprintf("legacy id %d", codecID)
		}
		return info, &UnsupportedVideoCodecError{
			Codec:  fmt.Sprintf("legacy FLV %s", name),
			Reason: "legacy FLV video codec is not supported",
		}
	}
	return info, nil
}

// videoPacketInfo inspects an RTMP video message payload and reports whether it
// is a sequence header, a keyframe (IDR), and which codec it carries. It
// supports both legacy FLV video tags (AVC=7, HEVC=12) and Enhanced RTMP
// (FourCC based) packets. Unsupported packets report an empty codec; the
// ingest path uses parseVideoPacket so it can reject them with a readable
// error and log.
func videoPacketInfo(payload []byte) (isSeq bool, isKey bool, codec string) {
	info, err := parseVideoPacket(payload)
	if err != nil {
		return false, false, ""
	}
	return info.IsSeqHeader, info.IsKeyFrame, info.Codec
}

// audioPacketInfo reports whether an RTMP audio payload is an AAC sequence
// header and returns the codec name when identifiable.
func audioPacketInfo(payload []byte) (isSeq bool, codec string) {
	if len(payload) == 0 {
		return false, ""
	}
	soundFormat := payload[0] >> 4
	switch soundFormat {
	case 10: // AAC
		codec = CodecAAC
		isSeq = len(payload) > 1 && payload[1] == 0
	case 2:
		codec = "MP3"
	case 13:
		codec = "Opus"
	}
	return isSeq, codec
}

// normalizeDataPayload strips the "@setDataFrame" wrapper that Flash/OBS
// encoders prepend to metadata so the payload starts directly with "onMetaData".
func normalizeDataPayload(payload []byte) []byte {
	if len(payload) == 0 {
		return payload
	}
	first, n, err := DecodeAMF0(payload)
	if err != nil {
		return payload
	}
	if s, ok := first.(string); ok && (s == "@setDataFrame" || s == "@clearDataFrame") {
		if s == "@clearDataFrame" {
			return nil
		}
		if n < len(payload) {
			return payload[n:]
		}
		return nil
	}
	return payload
}

// isOnMetaDataPayload reports whether an already @setDataFrame-normalized AMF0
// data payload starts with the "onMetaData" marker string (as opposed to
// |RtmpSampleAccess, onTextData, onCuePoint and similar side-channel data).
func isOnMetaDataPayload(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	first, _, err := DecodeAMF0(payload)
	if err != nil {
		return false
	}
	s, ok := first.(string)
	return ok && s == "onMetaData"
}

// MetadataInfo holds the few onMetaData fields worth surfacing in the UI.
type MetadataInfo struct {
	Width      int
	Height     int
	VideoCodec string
	AudioCodec string
}

// parseMetadata extracts width/height and codec hints from an AMF0 onMetaData payload.
func parseMetadata(payload []byte) MetadataInfo {
	var info MetadataInfo
	vals, err := DecodeAMF0All(payload)
	if err != nil || len(vals) < 2 {
		return info
	}
	name, ok := vals[0].(string)
	if !ok || name != "onMetaData" {
		return info
	}
	if w, ok := AmfNumber(vals[1], "width"); ok && w > 0 {
		info.Width = int(w)
	}
	if h, ok := AmfNumber(vals[1], "height"); ok && h > 0 {
		info.Height = int(h)
	}
	m := amfMap(vals[1])
	if m == nil {
		return info
	}
	switch v := m["videocodecid"].(type) {
	case float64:
		switch int(v) {
		case 7:
			info.VideoCodec = CodecH264
		case 12:
			info.VideoCodec = CodecH265
		}
	case string:
		info.VideoCodec = fourCCOrName(v)
	}
	switch v := m["audiocodecid"].(type) {
	case float64:
		if int(v) == 10 {
			info.AudioCodec = CodecAAC
		}
	case string:
		switch v {
		case "mp4a", "aac":
			info.AudioCodec = CodecAAC
		}
	}
	return info
}

func fourCCOrName(s string) string {
	switch s {
	case "avc1":
		return CodecH264
	case "hvc1", "hev1":
		return CodecH265
	case "av01":
		return CodecAV1
	case "vp09":
		return CodecVP9
	}
	return ""
}
