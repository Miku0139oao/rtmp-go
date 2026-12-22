package flv

import (
	"encoding/json"
	"net/http"

	"rtmp-relay/internal/rtmp"
)

// Serve streams app/streamKey from hub as a live FLV response. The caller is
// responsible for authentication. It returns 404 when the stream is not live.
func Serve(w http.ResponseWriter, r *http.Request, hub *rtmp.Hub, app, streamKey string) {
	stream := hub.Get(app, streamKey)
	if stream == nil {
		writeJSONError(w, http.StatusNotFound, "stream is not live")
		return
	}
	sub, err := hub.Subscribe(stream, "flv", 512)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "stream is not live")
		return
	}
	defer sub.Close()

	flusher, _ := w.(http.Flusher)
	h := w.Header()
	h.Set("Content-Type", "video/x-flv")
	h.Set("Cache-Control", "no-cache, no-store, must-revalidate")
	h.Set("Pragma", "no-cache")
	h.Set("Expires", "0")
	h.Set("X-Accel-Buffering", "no")
	h.Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusOK)

	snap := stream.Snapshot()
	if _, err := w.Write(Header(snap.HasAudio, snap.HasVideo)); err != nil {
		return
	}
	if flusher != nil {
		flusher.Flush()
	}

	var tsOffset uint32
	haveOffset := false

	writePacket := func(pkt rtmp.Packet) error {
		ts := uint32(0)
		if pkt.IsMedia() {
			if pkt.IsSeqHeader {
				ts = 0
			} else {
				if !haveOffset {
					tsOffset = pkt.Timestamp
					haveOffset = true
				}
				if pkt.Timestamp >= tsOffset {
					ts = pkt.Timestamp - tsOffset
				}
			}
		}
		return WriteTag(w, Tag{Type: pkt.TypeID, Timestamp: ts, Data: pkt.Payload})
	}

	// Cached metadata, sequence headers and the current GOP give the player an
	// instant first frame.
	for _, pkt := range sub.Init() {
		if pkt.TypeID != rtmp.MsgAudio && pkt.TypeID != rtmp.MsgVideo && pkt.TypeID != rtmp.MsgDataAMF0 {
			continue
		}
		if err := writePacket(pkt); err != nil {
			return
		}
	}
	if flusher != nil {
		flusher.Flush()
	}

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case pkt, ok := <-sub.C:
			if !ok {
				return
			}
			switch pkt.TypeID {
			case rtmp.MsgAudio, rtmp.MsgVideo, rtmp.MsgDataAMF0:
			default:
				continue
			}
			if err := writePacket(pkt); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
