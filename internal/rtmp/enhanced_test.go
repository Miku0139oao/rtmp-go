package rtmp

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestParseVideoPacketEnhancedAndUnsupported(t *testing.T) {
	type want struct {
		seq, key bool
		codec    string
		fourCC   string
	}
	ok := []struct {
		name    string
		payload []byte
		want    want
	}{
		{"avc1 SequenceStart", []byte{0x90, 'a', 'v', 'c', '1', 0x01}, want{true, false, CodecH264, "avc1"}},
		{"hvc1 CodedFrames key", []byte{0x91, 'h', 'v', 'c', '1', 0xAA}, want{false, true, CodecH265, "hvc1"}},
		{"hev1 CodedFramesX key", []byte{0x93, 'h', 'e', 'v', '1', 0xAA}, want{false, true, CodecH265, "hev1"}},
		{"av01 CodedFrames key", []byte{0x91, 'a', 'v', '0', '1', 0xAA}, want{false, true, CodecAV1, "av01"}},
		{"vp09 inter frame", []byte{0xA1, 'v', 'p', '0', '9', 0xAA}, want{false, false, CodecVP9, "vp09"}},
		{"hvc1 metadata packet", []byte{0x94, 'h', 'v', 'c', '1', 0xAA}, want{false, false, CodecH265, "hvc1"}},
		{"hvc1 SequenceEnd", []byte{0x92, 'h', 'v', 'c', '1'}, want{false, false, CodecH265, "hvc1"}},
	}
	for _, tc := range ok {
		info, err := parseVideoPacket(tc.payload)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", tc.name, err)
		}
		if info.IsSeqHeader != tc.want.seq || info.IsKeyFrame != tc.want.key || info.Codec != tc.want.codec || info.FourCC != tc.want.fourCC {
			t.Fatalf("%s: info = %+v, want %+v", tc.name, info, tc.want)
		}
	}

	bad := []struct {
		name    string
		payload []byte
		wantSub string
	}{
		{"empty payload", nil, "empty payload"},
		{"truncated enhanced header", []byte{0x91, 'h', 'v'}, "malformed Enhanced RTMP"},
		{"unknown fourCC", []byte{0x91, 'v', 'p', '0', '8', 0xAA}, `FourCC "vp08"`},
		{"non-printable fourCC", []byte{0x91, 'a', '\n', 0x00, 'b'}, `FourCC "a\\x0a\\x00b"`},
		{"legacy VP6", []byte{0x14, 0x00}, "VP6"},
		{"legacy Sorenson", []byte{0x12, 0x00}, "Sorenson H.263"},
		{"unknown legacy id", []byte{0x10, 0x00}, "legacy id 0"},
	}
	for _, tc := range bad {
		_, err := parseVideoPacket(tc.payload)
		if err == nil {
			t.Fatalf("%s: expected error, got nil", tc.name)
		}
		if !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("%s: error %q does not contain %q", tc.name, err, tc.wantSub)
		}
		if tc.name != "truncated enhanced header" && !strings.Contains(err.Error(), "unsupported video codec") {
			t.Fatalf("%s: error %q does not mention unsupported video codec", tc.name, err)
		}
		if strings.Contains(err.Error(), "\n") {
			t.Fatalf("%s: error %q contains a raw newline", tc.name, err)
		}
		var codecErr *UnsupportedVideoCodecError
		if tc.name != "truncated enhanced header" && !errors.As(err, &codecErr) {
			t.Fatalf("%s: error %T is not *UnsupportedVideoCodecError", tc.name, err)
		}
		if tc.name == "truncated enhanced header" && errors.As(err, &codecErr) {
			t.Fatalf("%s: malformed header should not be a codec error", tc.name)
		}
		if isSeq, isKey, codec := videoPacketInfo(tc.payload); isSeq || isKey || codec != "" {
			t.Fatalf("%s: videoPacketInfo wrapper = (%v, %v, %q), want false/false/empty", tc.name, isSeq, isKey, codec)
		}
	}
}

func TestEnhancedRTMPPassthroughAndUnsupportedRejection(t *testing.T) {
	hub := NewHub()
	srv := NewServer(hub)
	started := make(chan *Stream, 1)
	ended := make(chan *Stream, 1)
	srv.Authorize = func(ctx context.Context, app, key string) (*PublishCredentials, error) {
		return &PublishCredentials{StreamKeyID: 42, UserID: 1, Username: "u", Allowed: true}, nil
	}
	srv.OnPublishStart = func(s *Stream) { started <- s }
	srv.OnPublishEnd = func(s *Stream) { ended <- s }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close(); hub.KickAll() })

	url := "rtmp://127.0.0.1:" + itoaPort(ln.Addr().(*net.TCPAddr).Port) + "/live/secret-stream-key-value"
	client, err := PublishWithOptions(context.Background(), url, 3*time.Second, PublishOptions{AllowPrivateNetworks: true})
	if err != nil {
		t.Fatalf("PublishWithOptions: %v", err)
	}
	defer client.Close()

	var stream *Stream
	select {
	case stream = <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not start the published stream")
	}
	sub, err := hub.Subscribe(stream, "test", 16)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	// Enhanced RTMP hvc1 sequence header, keyframe and inter frame are forwarded
	// byte-for-byte to subscribers.
	seq := []byte{0x90, 'h', 'v', 'c', '1', 0x01, 0x02, 0x03}
	key := []byte{0x91, 'h', 'v', 'c', '1', 0xAA, 0xBB}
	inter := []byte{0xA1, 'h', 'v', 'c', '1', 0xCC, 0xDD}
	for _, p := range []struct {
		payload []byte
		ts      uint32
	}{
		{seq, 0}, {key, 100}, {inter, 140},
	} {
		if err := client.WriteVideo(p.ts, p.payload); err != nil {
			t.Fatalf("WriteVideo: %v", err)
		}
	}
	got := make([]Packet, 0, 3)
	timeout := time.After(2 * time.Second)
	for len(got) < 3 {
		select {
		case pkt := <-sub.C:
			got = append(got, pkt)
		case <-timeout:
			t.Fatalf("received %d/3 packets", len(got))
		}
	}
	if !bytes.Equal(got[0].Payload, seq) || !got[0].IsSeqHeader || got[0].IsKeyFrame {
		t.Fatalf("seq packet = %+v, want raw payload flagged as sequence header", got[0])
	}
	if !bytes.Equal(got[1].Payload, key) || got[1].IsSeqHeader || !got[1].IsKeyFrame {
		t.Fatalf("key packet = %+v, want raw payload flagged as keyframe", got[1])
	}
	if !bytes.Equal(got[2].Payload, inter) || got[2].IsSeqHeader || got[2].IsKeyFrame {
		t.Fatalf("inter packet = %+v, want raw payload flagged as non-keyframe", got[2])
	}
	snaps := hub.Snapshots()
	if len(snaps) != 1 || snaps[0].VideoCodec != CodecH265 {
		t.Fatalf("stream snapshots = %+v, want one stream with video codec %q", snaps, CodecH265)
	}

	// An unsupported FourCC is rejected: the publisher gets a readable onStatus
	// error, the connection closes, and the invalid packet never reaches
	// subscribers/relays/recordings.
	bad := []byte{0x91, 'v', 'p', '0', '8', 0xEE}
	if err := client.WriteVideo(180, bad); err != nil {
		t.Fatalf("WriteVideo unsupported: %v", err)
	}
	select {
	case <-client.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("server did not close the connection after an unsupported video codec")
	}
	if err := client.Err(); err == nil || !strings.Contains(err.Error(), "unsupported video codec") || !strings.Contains(err.Error(), `FourCC "vp08"`) {
		t.Fatalf("client error = %v, want readable unsupported-video-codec error naming vp08", err)
	}
	select {
	case s := <-ended:
		if s != stream {
			t.Fatalf("ended stream = %p, want %p", s, stream)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not end the publish after rejecting the codec")
	}
	for {
		select {
		case pkt, ok := <-sub.C:
			if !ok {
				return
			}
			if bytes.Equal(pkt.Payload, bad) || (len(pkt.Payload) >= 5 && string(pkt.Payload[1:5]) == "vp08") {
				t.Fatalf("unsupported packet reached subscriber: %+v", pkt)
			}
		default:
			return
		}
	}
}
