package rtmp

import (
	"testing"
	"time"
)

func videoSeqH264() []byte { return []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x01, 0x64, 0x00, 0x1f} }
func audioSeqAAC() []byte  { return []byte{0xAF, 0x00, 0x12, 0x10} }
func keyFrame(n byte) []byte {
	return append([]byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x00}, n)
}
func interFrame(n byte) []byte {
	return append([]byte{0x27, 0x01, 0x00, 0x00, 0x00, 0x00}, n)
}
func audioFrame(n byte) []byte { return append([]byte{0xAF, 0x01, 0x00, 0x00}, n) }
func metadataPacket() Packet {
	payload, _ := EncodeAMF0("onMetaData", ECMAArray{"width": float64(1920), "height": float64(1080), "videocodecid": float64(7), "audiocodecid": float64(10)})
	return Packet{TypeID: msgDataAMF0, Payload: payload}
}

func TestMediaClassification(t *testing.T) {
	if isSeq, isKey, codec := videoPacketInfo(videoSeqH264()); !isSeq || isKey || codec != CodecH264 {
		t.Fatalf("AVC seq header: seq=%v key=%v codec=%q", isSeq, isKey, codec)
	}
	if isSeq, isKey, codec := videoPacketInfo(keyFrame(1)); isSeq || !isKey || codec != CodecH264 {
		t.Fatalf("AVC keyframe: seq=%v key=%v codec=%q", isSeq, isKey, codec)
	}
	if isSeq, isKey, _ := videoPacketInfo(interFrame(1)); isSeq || isKey {
		t.Fatalf("AVC inter frame misclassified: seq=%v key=%v", isSeq, isKey)
	}
	// HEVC legacy codec id 12.
	hevcSeq := []byte{0x1C, 0x00, 0x00, 0x00, 0x00, 0x01}
	if isSeq, _, codec := videoPacketInfo(hevcSeq); !isSeq || codec != CodecH265 {
		t.Fatalf("HEVC seq header: seq=%v codec=%q", isSeq, codec)
	}
	// Enhanced RTMP (FourCC hvc1), SequenceStart packet type 0 / CodedFrames keyframe type 1.
	enhSeq := []byte{0x80 | 0x10, 'h', 'v', 'c', '1', 0x01, 0x02}
	if isSeq, isKey, codec := videoPacketInfo(enhSeq); !isSeq || isKey || codec != CodecH265 {
		t.Fatalf("enhanced HEVC seq: seq=%v key=%v codec=%q", isSeq, isKey, codec)
	}
	enhKey := []byte{0x80 | 0x10 | 0x01, 'h', 'v', 'c', '1', 0x00, 0x00, 0x00, 0xAA}
	if isSeq, isKey, codec := videoPacketInfo(enhKey); isSeq || !isKey || codec != CodecH265 {
		t.Fatalf("enhanced HEVC key: seq=%v key=%v codec=%q", isSeq, isKey, codec)
	}
	if isSeq, codec := audioPacketInfo(audioSeqAAC()); !isSeq || codec != CodecAAC {
		t.Fatalf("AAC seq: seq=%v codec=%q", isSeq, codec)
	}
	if isSeq, codec := audioPacketInfo(audioFrame(1)); isSeq || codec != CodecAAC {
		t.Fatalf("AAC frame: seq=%v codec=%q", isSeq, codec)
	}
}

func TestNormalizeAndParseMetadata(t *testing.T) {
	wrapped, _ := EncodeAMF0("@setDataFrame", "onMetaData", ECMAArray{"width": float64(1280), "height": float64(720), "videocodecid": "avc1", "audiocodecid": "mp4a"})
	norm := normalizeDataPayload(wrapped)
	vals, err := DecodeAMF0All(norm)
	if err != nil || len(vals) != 2 || vals[0] != "onMetaData" {
		t.Fatalf("normalized payload = %v, %v", vals, err)
	}
	info := parseMetadata(norm)
	if info.Width != 1280 || info.Height != 720 || info.VideoCodec != CodecH264 || info.AudioCodec != CodecAAC {
		t.Fatalf("metadata info = %+v", info)
	}
	// Already-normalized payload stays untouched.
	plain, _ := EncodeAMF0("onMetaData", ECMAArray{"width": float64(640)})
	if string(normalizeDataPayload(plain)) != string(plain) {
		t.Fatal("plain onMetaData payload was modified")
	}
}

func TestHubNonBlockingFanOut(t *testing.T) {
	hub := NewHub()
	s, old := hub.Register(PublishInfo{App: "live", StreamKey: "k1", StreamKeyID: 1}, nil)
	if old != nil {
		t.Fatal("unexpected replaced stream")
	}
	defer hub.Unregister(s)

	fast, err := hub.Subscribe(s, "test", 256)
	if err != nil {
		t.Fatalf("Subscribe fast: %v", err)
	}
	slow, err := hub.Subscribe(s, "flv", 1) // never read from this one
	if err != nil {
		t.Fatalf("Subscribe slow: %v", err)
	}
	defer fast.Close()
	defer slow.Close()

	const total = 200
	got := make(chan int, 1)
	go func() {
		count := 0
		for count < total {
			select {
			case <-fast.C:
				count++
			case <-time.After(3 * time.Second):
				got <- -1
				return
			}
		}
		got <- count
	}()

	start := time.Now()
	for i := 0; i < total; i++ {
		hub.Publish(s, Packet{TypeID: msgAudio, Timestamp: uint32(i * 20), Payload: audioFrame(byte(i))})
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("publishing %d packets took %v; fan-out is blocking", total, elapsed)
	}
	select {
	case n := <-got:
		if n != total {
			t.Fatalf("fast subscriber received %d packets, want %d", n, total)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("fast subscriber timed out")
	}

	// Slow subscriber's buffer holds 1 packet; the remaining 199 must have been dropped, not blocked.
	if d := slow.Dropped(); d != total-1 {
		t.Fatalf("slow subscriber dropped %d, want %d", d, total-1)
	}

	snap := s.Snapshot()
	if snap.Viewers != 1 {
		t.Fatalf("viewers = %d, want 1 (only flv subscribers count)", snap.Viewers)
	}
	slow.Close()
	if v := s.Snapshot().Viewers; v != 0 {
		t.Fatalf("viewers after slow close = %d, want 0", v)
	}
}

func TestHubGOPCacheAndInit(t *testing.T) {
	hub := NewHub()
	s, _ := hub.Register(PublishInfo{App: "live", StreamKey: "k2", StreamKeyID: 2}, nil)
	defer hub.Unregister(s)

	hub.Publish(s, metadataPacket())
	hub.Publish(s, Packet{TypeID: msgVideo, Timestamp: 0, Payload: videoSeqH264(), IsSeqHeader: true})
	hub.Publish(s, Packet{TypeID: msgAudio, Timestamp: 0, Payload: audioSeqAAC(), IsSeqHeader: true})

	// Frames before the first keyframe must not be cached in the GOP.
	hub.Publish(s, Packet{TypeID: msgVideo, Timestamp: 10, Payload: interFrame(1)})
	// First GOP.
	hub.Publish(s, Packet{TypeID: msgVideo, Timestamp: 100, Payload: keyFrame(10), IsKeyFrame: true})
	hub.Publish(s, Packet{TypeID: msgAudio, Timestamp: 110, Payload: audioFrame(11)})
	hub.Publish(s, Packet{TypeID: msgVideo, Timestamp: 120, Payload: interFrame(12)})
	// Second keyframe resets the GOP cache.
	hub.Publish(s, Packet{TypeID: msgVideo, Timestamp: 200, Payload: keyFrame(20), IsKeyFrame: true})
	hub.Publish(s, Packet{TypeID: msgAudio, Timestamp: 210, Payload: audioFrame(21)})
	hub.Publish(s, Packet{TypeID: msgVideo, Timestamp: 220, Payload: interFrame(22)})

	sub, err := hub.Subscribe(s, "flv", 16)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	init := sub.Init()
	// meta, video seq, audio seq, keyframe(20), audio(21), inter(22)
	if len(init) != 6 {
		t.Fatalf("init has %d packets, want 6", len(init))
	}
	if init[0].TypeID != msgDataAMF0 || !init[1].IsSeqHeader || init[1].TypeID != msgVideo || !init[2].IsSeqHeader || init[2].TypeID != msgAudio {
		t.Fatalf("init headers wrong: %d/%d/%d", init[0].TypeID, init[1].TypeID, init[2].TypeID)
	}
	if !init[3].IsKeyFrame || init[3].Timestamp != 200 || init[4].Timestamp != 210 || init[5].Timestamp != 220 {
		t.Fatalf("init GOP wrong: %+v", init[3:])
	}
	if init[5].Payload[len(init[5].Payload)-1] != 22 {
		t.Fatalf("init GOP payload wrong: % x", init[5].Payload)
	}

	snap := s.Snapshot()
	if snap.VideoCodec != CodecH264 || snap.AudioCodec != CodecAAC || snap.Width != 1920 || snap.Height != 1080 {
		t.Fatalf("snapshot codec info = %+v", snap)
	}
	if snap.VideoFrames != 5 || snap.AudioFrames != 2 {
		t.Fatalf("frame counters = video:%d audio:%d, want 5/2 (sequence headers excluded)", snap.VideoFrames, snap.AudioFrames)
	}

	// Live packets continue after the snapshot.
	hub.Publish(s, Packet{TypeID: msgVideo, Timestamp: 240, Payload: interFrame(24)})
	select {
	case pkt := <-sub.C:
		if pkt.Timestamp != 240 || pkt.Payload[len(pkt.Payload)-1] != 24 {
			t.Fatalf("live packet = %+v", pkt)
		}
	case <-time.After(time.Second):
		t.Fatal("live packet not delivered")
	}

	// Unregister closes subscriber channels.
	hub.Unregister(s)
	select {
	case _, ok := <-sub.C:
		if ok {
			// Drain any buffered packet first.
			for {
				if _, ok := <-sub.C; !ok {
					break
				}
			}
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber channel was not closed on Unregister")
	}
	if hub.Get("live", "k2") != nil {
		t.Fatal("stream still registered after Unregister")
	}
}

func TestHubReplaceStreamKicksOld(t *testing.T) {
	hub := NewHub()
	kicked := make(chan struct{}, 2)
	s1, old1 := hub.Register(PublishInfo{App: "live", StreamKey: "dup", StreamKeyID: 5}, func() { kicked <- struct{}{} })
	if old1 != nil {
		t.Fatal("first register should not replace anything")
	}
	s2, old2 := hub.Register(PublishInfo{App: "live", StreamKey: "dup", StreamKeyID: 5}, func() { kicked <- struct{}{} })
	if old2 != s1 {
		t.Fatalf("second register replaced %p, want %p", old2, s1)
	}
	old2.Kick()
	select {
	case <-kicked:
	case <-time.After(time.Second):
		t.Fatal("old stream was not kicked")
	}
	if hub.Get("live", "dup") != s2 {
		t.Fatal("active stream is not the replacement")
	}
	// Unregistering the old stream must not remove the new one.
	hub.Unregister(s1)
	if hub.Get("live", "dup") != s2 {
		t.Fatal("old Unregister removed the replacement stream")
	}
	if _, err := hub.Subscribe(s1, "test", 4); err == nil {
		t.Fatal("closed stream accepted a subscriber")
	}
}

func TestHubKickUserAndStreamKey(t *testing.T) {
	hub := NewHub()
	var closed [3]bool
	reg := func(app, key string, keyID, userID int64, idx int, closeFn func()) *Stream {
		s, _ := hub.Register(PublishInfo{App: app, StreamKey: key, StreamKeyID: keyID, UserID: userID}, closeFn)
		return s
	}
	reg("live", "a", 1, 10, 0, func() { closed[0] = true })
	reg("live", "b", 2, 10, 1, func() { closed[1] = true })
	reg("live", "c", 3, 20, 2, func() { closed[2] = true })

	if n := hub.KickUser(10); n != 2 || !closed[0] || !closed[1] || closed[2] {
		t.Fatalf("KickUser = %d, closed=%v", n, closed)
	}
	if s := hub.FindByStreamKeyID(3); s == nil {
		t.Fatal("FindByStreamKeyID(3) = nil")
	}
	if n := hub.KickStreamKey(3); n != 1 || !closed[2] {
		t.Fatalf("KickStreamKey = %d, closed=%v", n, closed)
	}
	if s := hub.FindByID(999); s != nil {
		t.Fatal("FindByID(999) should be nil")
	}
}
