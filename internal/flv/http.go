package flv

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"rtmp-relay/internal/rtmp"
)

// errEpochChanged is returned when a publisher resumes the stream during its
// ingest grace period while an FLV response is in progress. The FLV header
// flags were fixed when the response started, so the response is ended cleanly
// instead; the player reconnects and receives a header matching the resumed
// publisher's tracks.
var errEpochChanged = errors.New("flv: publisher epoch changed")

const (
	// flvWriteTimeout bounds each response write so a viewer that stops reading
	// cannot pin the handler goroutine forever.
	flvWriteTimeout = 15 * time.Second
	// flvTrackGrace is how long Serve waits for the second track to show up
	// before fixing the FLV header flags.
	flvTrackGrace = 250 * time.Millisecond
)

func setFLVHeaders(h http.Header) {
	h.Set("Content-Type", "video/x-flv")
	h.Set("Cache-Control", "no-cache, no-store, must-revalidate")
	h.Set("Pragma", "no-cache")
	h.Set("Expires", "0")
	h.Set("X-Accel-Buffering", "no")
	h.Set("Access-Control-Allow-Origin", "*")
}

// Serve streams app/streamKey from hub as a live FLV response. The caller is
// responsible for authentication. It returns 404 when the stream is not live.
func Serve(w http.ResponseWriter, r *http.Request, hub *rtmp.Hub, app, streamKey string) {
	stream := hub.Get(app, streamKey)
	if stream == nil {
		writeJSONError(w, http.StatusNotFound, "stream is not live")
		return
	}
	if r.Method == http.MethodHead {
		// HEAD answers with headers only: no subscription, no viewer, no body.
		setFLVHeaders(w.Header())
		w.WriteHeader(http.StatusOK)
		return
	}
	sub, err := hub.Subscribe(stream, "flv", 512)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "stream is not live")
		return
	}
	defer sub.Close()

	ctx := r.Context()
	rc := http.NewResponseController(w)

	// Packets that arrive while we are still deciding the header flags are
	// buffered here and written right after the cached Init packets.
	var pending []rtmp.Packet

	// FLV header flags must reflect the tracks the stream actually carries: a
	// player such as mpegts.js waits forever for a track that the flags claim
	// but that never arrives. If no media has been seen yet, wait for the first
	// media packet; then give the other track a short grace period.
	snap := stream.Snapshot()
	if !snap.HasAudio && !snap.HasVideo {
	waitFirst:
		for {
			select {
			case <-ctx.Done():
				return
			case pkt, ok := <-sub.C:
				if !ok {
					return
				}
				pending = append(pending, pkt)
				break waitFirst
			}
		}
	}
	snap = stream.Snapshot()
	if !(snap.HasAudio && snap.HasVideo) {
		timer := time.NewTimer(flvTrackGrace)
	waitGrace:
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case pkt, ok := <-sub.C:
				if !ok {
					timer.Stop()
					return
				}
				pending = append(pending, pkt)
				s := stream.Snapshot()
				if s.HasAudio && s.HasVideo {
					timer.Stop()
					break waitGrace
				}
			case <-timer.C:
				break waitGrace
			}
		}
	}
	snap = stream.Snapshot()
	hasAudio, hasVideo := snap.HasAudio, snap.HasVideo
	if !hasAudio && !hasVideo {
		// Only non-media data arrived during the wait; fall back to both tracks
		// until the first audio/video packets are classified below.
		hasAudio, hasVideo = true, true
	}

	setFLVHeaders(w.Header())
	w.WriteHeader(http.StatusOK)
	_ = rc.SetWriteDeadline(time.Now().Add(flvWriteTimeout))
	if _, err := w.Write(Header(hasAudio, hasVideo)); err != nil {
		return
	}
	_ = rc.Flush()

	var rebaser rtmp.TimestampRebaser
	var epoch uint64
	haveEpoch := false
	writePacket := func(pkt rtmp.Packet) error {
		// A packet epoch change means a reconnecting publisher resumed the
		// stream during its grace period. The FLV header flags cannot be
		// changed mid-response (the resumed publisher may have different
		// tracks), so end the response; the client reconnects for a fresh
		// header and timeline.
		if haveEpoch && pkt.Epoch != epoch {
			return errEpochChanged
		}
		epoch = pkt.Epoch
		haveEpoch = true
		ts := uint32(0)
		if pkt.IsMedia() && !pkt.IsSeqHeader {
			ts = rebaser.Map(pkt.Timestamp)
		}
		return writeTag(rc, w, Tag{Type: pkt.TypeID, Timestamp: ts, Data: pkt.Payload})
	}

	// awaitingKey: when the cache holds no complete GOP (or the stream has not
	// produced a keyframe yet), drop video delta frames until the next keyframe
	// so the decoder never starts mid-GOP.
	awaitingKey := true
	writeOne := func(pkt rtmp.Packet) error {
		switch pkt.TypeID {
		case rtmp.MsgAudio, rtmp.MsgVideo, rtmp.MsgDataAMF0:
		default:
			return nil
		}
		if awaitingKey && pkt.IsVideo() && !pkt.IsSeqHeader {
			if !pkt.IsKeyFrame {
				return nil
			}
			awaitingKey = false
		}
		return writePacket(pkt)
	}

	// Cached metadata, sequence headers and the current GOP give the player an
	// instant first frame.
	init := sub.Init()
	for _, pkt := range init {
		if err := writeOne(pkt); err != nil {
			return
		}
	}
	if len(init) > 0 {
		_ = rc.Flush()
	}
	for _, pkt := range pending {
		if err := writeOne(pkt); err != nil {
			return
		}
	}
	if len(pending) > 0 {
		_ = rc.Flush()
	}

	lastDropped := sub.Dropped()
	for {
		select {
		case <-ctx.Done():
			return
		case pkt, ok := <-sub.C:
			if !ok {
				return
			}
			if sub.Dropped() > lastDropped {
				// The viewer fell behind and packets were skipped; end the
				// response so the player reconnects and resumes from the GOP.
				return
			}
			if err := writeOne(pkt); err != nil {
				return
			}
			_ = rc.Flush()
		}
	}
}

// writeTag writes one FLV tag under a fresh write deadline.
func writeTag(rc *http.ResponseController, w http.ResponseWriter, tag Tag) error {
	_ = rc.SetWriteDeadline(time.Now().Add(flvWriteTimeout))
	buf, err := EncodeTag(tag)
	if err != nil {
		return err
	}
	_, err = w.Write(buf)
	return err
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
