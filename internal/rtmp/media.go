package rtmp

// Codec names surfaced to the API/UI.
const (
	CodecH264 = "H.264"
	CodecH265 = "H.265"
	CodecAV1  = "AV1"
	CodecVP9  = "VP9"
	CodecAAC  = "AAC"
)

// videoPacketInfo inspects an RTMP video message payload and reports whether it
// is a sequence header, a keyframe (IDR), and which codec it carries. It
// supports both legacy FLV video tags (AVC=7, HEVC=12) and Enhanced RTMP
// (FourCC based) packets.
func videoPacketInfo(payload []byte) (isSeq bool, isKey bool, codec string) {
	if len(payload) == 0 {
		return false, false, ""
	}
	b0 := payload[0]
	// Enhanced RTMP: high bit of the first byte set, FourCC follows.
	if b0&0x80 != 0 {
		frameType := (b0 >> 4) & 0x07
		packetType := b0 & 0x0F
		if len(payload) >= 5 {
			fourCC := string(payload[1:5])
			switch fourCC {
			case "avc1":
				codec = CodecH264
			case "hvc1", "hev1":
				codec = CodecH265
			case "av01":
				codec = CodecAV1
			case "vp09":
				codec = CodecVP9
			}
		}
		isSeq = packetType == 0
		isKey = frameType == 1 && (packetType == 1 || packetType == 3)
		return isSeq, isKey, codec
	}

	frameType := b0 >> 4
	codecID := b0 & 0x0F
	switch codecID {
	case 7: // AVC
		codec = CodecH264
		isSeq = len(payload) > 1 && payload[1] == 0
		isKey = frameType == 1
	case 12: // HEVC (legacy signalling)
		codec = CodecH265
		isSeq = len(payload) > 1 && payload[1] == 0
		isKey = frameType == 1
	default:
		isKey = frameType == 1
	}
	if isSeq {
		return true, false, codec
	}
	return false, isKey, codec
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
