package flv

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"rtmp-relay/internal/rtmp"
)

func TestHeader(t *testing.T) {
	cases := []struct {
		audio, video bool
		flags        byte
	}{
		{true, true, 0x05},
		{true, false, 0x04},
		{false, true, 0x01},
		{false, false, 0x05},
	}
	for _, tc := range cases {
		h := Header(tc.audio, tc.video)
		if len(h) != 13 {
			t.Fatalf("header length = %d, want 13", len(h))
		}
		if string(h[:3]) != "FLV" || h[3] != 1 || h[4] != tc.flags {
			t.Fatalf("header = % x, want FLV v1 flags %#x", h, tc.flags)
		}
		if binary.BigEndian.Uint32(h[5:9]) != 9 || binary.BigEndian.Uint32(h[9:13]) != 0 {
			t.Fatalf("header offset/prevsize wrong: % x", h)
		}
	}
}

func TestEncodeTag(t *testing.T) {
	enc, err := EncodeTag(Tag{Type: TagVideo, Timestamp: 0x01020304, Data: []byte{1, 2, 3}})
	if err != nil {
		t.Fatalf("EncodeTag: %v", err)
	}
	want := []byte{
		TagVideo,
		0x00, 0x00, 0x03, // data size
		0x02, 0x03, 0x04, 0x01, // timestamp (lower 24 + extended)
		0x00, 0x00, 0x00, // stream id
		1, 2, 3, // payload
		0x00, 0x00, 0x00, 14, // previous tag size = 11 + 3
	}
	if !bytes.Equal(enc, want) {
		t.Fatalf("encoded tag = % x\nwant          % x", enc, want)
	}
	if _, err := EncodeTag(Tag{Type: TagVideo, Data: make([]byte, 0x1000000)}); err == nil {
		t.Fatal("expected error for payload > 16MiB")
	}
}

func TestServeNotLive(t *testing.T) {
	hub := rtmp.NewHub()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/live/live/nope.flv", nil)
	Serve(rec, req, hub, "live", "nope")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] == "" {
		t.Fatalf("expected JSON error body, got %q", rec.Body.String())
	}
}

type flvTag struct {
	Type uint8
	TS   uint32
	Data []byte
}

func readFLVTag(r io.Reader) (flvTag, error) {
	var hdr [11]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return flvTag{}, err
	}
	size := uint32(hdr[1])<<16 | uint32(hdr[2])<<8 | uint32(hdr[3])
	ts := uint32(hdr[4])<<16 | uint32(hdr[5])<<8 | uint32(hdr[6]) | uint32(hdr[7])<<24
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return flvTag{}, err
	}
	var prev [4]byte
	if _, err := io.ReadFull(r, prev[:]); err != nil {
		return flvTag{}, err
	}
	if got := binary.BigEndian.Uint32(prev[:]); got != size+11 {
		return flvTag{}, io.ErrUnexpectedEOF
	}
	return flvTag{Type: hdr[0], TS: ts, Data: data}, nil
}

func TestServeStreamsCachedThenLive(t *testing.T) {
	hub := rtmp.NewHub()
	s, _ := hub.Register(rtmp.PublishInfo{App: "live", StreamKey: "key", StreamKeyID: 1, UserID: 1, Username: "u"}, nil)
	defer hub.Unregister(s)

	meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(1920), "height": float64(1080)})
	vseq := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f, 0x00}
	aseq := []byte{0xAF, 0x00, 0x12, 0x10}
	key := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11, 0x22}
	inter := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x33, 0x44}
	audio := []byte{0xAF, 0x01, 0x00, 0x00, 0x55}

	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Timestamp: 0, Payload: meta})
	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 0, Payload: vseq, IsSeqHeader: true})
	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: 0, Payload: aseq, IsSeqHeader: true})
	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 1000, Payload: key, IsKeyFrame: true})
	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 1040, Payload: inter})
	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgAudio, Timestamp: 1040, Payload: audio})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Serve(w, r, hub, "live", "key")
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET flv: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "video/x-flv" {
		t.Fatalf("Content-Type = %q, want video/x-flv", ct)
	}
	if resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("X-Accel-Buffering = %q, want no", resp.Header.Get("X-Accel-Buffering"))
	}

	var hdr [13]byte
	if _, err := io.ReadFull(resp.Body, hdr[:]); err != nil {
		t.Fatalf("read FLV header: %v", err)
	}
	if string(hdr[:3]) != "FLV" || hdr[4] != 0x05 {
		t.Fatalf("FLV header = % x", hdr)
	}

	// Cached packets: metadata, video seq, audio seq, keyframe, inter, audio.
	wantInit := []struct {
		typ uint8
		ts  uint32
	}{
		{TagScript, 0}, {TagVideo, 0}, {TagAudio, 0}, {TagVideo, 0}, {TagVideo, 40}, {TagAudio, 40},
	}
	for i, w := range wantInit {
		tag, err := readFLVTag(resp.Body)
		if err != nil {
			t.Fatalf("read init tag %d: %v", i, err)
		}
		if tag.Type != w.typ || tag.TS != w.ts {
			t.Fatalf("init tag %d = type %d ts %d, want type %d ts %d", i, tag.Type, tag.TS, w.typ, w.ts)
		}
	}

	// The viewer is counted while connected.
	deadline := time.Now().Add(time.Second)
	for s.Snapshot().Viewers != 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if v := s.Snapshot().Viewers; v != 1 {
		t.Fatalf("viewers while streaming = %d, want 1", v)
	}

	// Live packets are rebased to the same timeline (1080 - 1000 = 80).
	live := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x66, 0x77}
	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 1080, Payload: live})
	tag, err := readFLVTag(resp.Body)
	if err != nil {
		t.Fatalf("read live tag: %v", err)
	}
	if tag.Type != TagVideo || tag.TS != 80 || !bytes.Equal(tag.Data, live) {
		t.Fatalf("live tag = type %d ts %d data % x", tag.Type, tag.TS, tag.Data)
	}

	// The publisher reconnects through the ingest grace period and restarts
	// its clock at 0, now with video only. The FLV header flags were fixed when
	// the response started, so the response ends cleanly at the epoch change
	// instead of mixing old flags with the new publisher; the viewer reconnects
	// and receives a fresh header for the new track layout.
	hub.SetGracePeriod(time.Second)
	if !hub.BeginGrace(s) {
		t.Fatal("BeginGrace returned false")
	}
	resumed, replaced := hub.Register(s.Info(), nil)
	if resumed != s || replaced != nil {
		t.Fatalf("Register during grace = (%p, %p), want the same stream resumed", resumed, replaced)
	}
	key2 := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x88, 0x99}
	inter2 := []byte{0x27, 0x01, 0x00, 0x00, 0x00, 0xAA, 0xBB}
	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 0, Payload: key2, IsKeyFrame: true})
	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 40, Payload: inter2})
	if tag, err := readFLVTag(resp.Body); err == nil {
		t.Fatalf("FLV response continued across a publisher epoch change with tag type %d ts %d", tag.Type, tag.TS)
	}

	// A new viewer reconnects and gets a fresh header reflecting the resumed
	// publisher's tracks (video only) and a timeline starting at 0.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodGet, srv.URL, nil)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("GET flv after resume: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("status after resume = %d, want 200", resp2.StatusCode)
	}
	var hdr2 [13]byte
	if _, err := io.ReadFull(resp2.Body, hdr2[:]); err != nil {
		t.Fatalf("read FLV header after resume: %v", err)
	}
	if string(hdr2[:3]) != "FLV" || hdr2[4] != 0x01 {
		t.Fatalf("FLV header after resume = % x, want video-only flags 0x01", hdr2)
	}
	firstTag, err := readFLVTag(resp2.Body)
	if err != nil {
		t.Fatalf("read first tag after resume: %v", err)
	}
	if firstTag.Type != TagVideo || firstTag.TS != 0 || !bytes.Equal(firstTag.Data, key2) {
		t.Fatalf("first tag after resume = type %d ts %d data % x, want keyframe at ts 0", firstTag.Type, firstTag.TS, firstTag.Data)
	}
	secondTag, err := readFLVTag(resp2.Body)
	if err != nil {
		t.Fatalf("read second tag after resume: %v", err)
	}
	if secondTag.Type != TagVideo || secondTag.TS != 40 || !bytes.Equal(secondTag.Data, inter2) {
		t.Fatalf("second tag after resume = type %d ts %d data % x, want video at ts 40", secondTag.Type, secondTag.TS, secondTag.Data)
	}

	// Disconnecting the clients must release the subscribers and decrement viewers.
	cancel()
	cancel2()
	deadline = time.Now().Add(2 * time.Second)
	for s.Snapshot().Viewers != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if v := s.Snapshot().Viewers; v != 0 {
		t.Fatalf("viewers after disconnect = %d, want 0", v)
	}
}
