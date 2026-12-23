package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rtmp-relay/internal/record"
	"rtmp-relay/internal/rtmp"
)

func TestLifecycleRecordsStreamPerKeyToggleAndFlushesOnShutdown(t *testing.T) {
	ctx := context.Background()
	lc, database, hub, keyID, _ := newLifecycleTest(t)
	dir := t.TempDir()
	rec := record.NewManager(hub, record.Options{Enabled: true, Dir: dir, Logf: t.Logf})
	lc.recorder = rec
	defer rec.Close()

	s := registerTestStream(hub, keyID)
	lc.onPublishStart(s)
	if _, ok := rec.Status(s.ID); !ok {
		t.Fatal("recording did not start for a stream key with record_enabled=true")
	}
	meta, _ := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{"width": float64(640), "height": float64(360)})
	key := []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x11}
	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgDataAMF0, Payload: meta})
	hub.Publish(s, rtmp.Packet{TypeID: rtmp.MsgVideo, Timestamp: 100, Payload: key, IsKeyFrame: true})

	// Graceful shutdown still flushes and finalizes the recording file.
	lc.shuttingDown.Store(true)
	hub.Unregister(s)
	lc.onPublishEnd(s)
	lc.shuttingDown.Store(false)
	if _, ok := rec.Status(s.ID); ok {
		t.Fatal("recording session survived publish end")
	}
	// Stop only signals the writer; CloseAll waits for the background flush.
	rec.CloseAll()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read recordings dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("recordings = %d, want 1", len(entries))
	}
	name := entries[0].Name()
	if strings.Contains(name, "key-1") || strings.Contains(name, ".db") {
		t.Fatalf("recording file name leaks sensitive text: %q", name)
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read recording: %v", err)
	}
	if len(data) < 13 || string(data[:3]) != "FLV" {
		t.Fatalf("recording is not a valid FLV file: len=%d", len(data))
	}

	// A stream key with record_enabled=false is not recorded even when the
	// global recorder is enabled.
	k, err := database.GetStreamKey(ctx, keyID)
	if err != nil {
		t.Fatalf("GetStreamKey: %v", err)
	}
	k.RecordEnabled = false
	if _, err := database.UpdateStreamKey(ctx, k); err != nil {
		t.Fatalf("UpdateStreamKey: %v", err)
	}
	s2 := registerTestStream(hub, keyID)
	lc.onPublishStart(s2)
	if _, ok := rec.Status(s2.ID); ok {
		t.Fatal("recording started for a stream key with record_enabled=false")
	}
	hub.Unregister(s2)
	lc.onPublishEnd(s2)
}
