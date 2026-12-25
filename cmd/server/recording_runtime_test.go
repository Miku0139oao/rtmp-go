package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/record"
	"rtmp-relay/internal/recsettings"
	"rtmp-relay/internal/rtmp"
)

func TestRecordingRuntimeApplySwapsManagersAndRejectsAfterClose(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone binary not installed")
	}
	database, err := db.Open(filepath.Join(t.TempDir(), "rt.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer database.Close()
	dir := t.TempDir()
	dest := filepath.Join(t.TempDir(), "cloud-out")
	hub := rtmp.NewHub()
	defaults := recsettings.Defaults{Settings: recsettings.Settings{
		Enabled: false, MaxTotalGB: 10, Concurrency: 1, MaxAttempts: 5, RcloneBin: rcloneBin,
	}}
	rr := newRecordingRuntime(database, dir, defaults, t.Logf)
	recorder := record.NewManager(hub, record.Options{
		Enabled: false, Dir: dir,
		OnFinalized: rr.enqueue, IsProtected: rr.isProtected, Logf: t.Logf,
	})
	rr.setRecorder(recorder)
	rr.start(recsettings.Effective(defaults, recsettings.Overrides{}))
	if rr.CurrentUploads().Enabled() {
		t.Fatal("cloud enabled at start")
	}

	// A local-only recording file that exists before cloud upload is enabled.
	name := "key1_20261226-100000Z_s3_runtime01.flv"
	payload := []byte("runtime-settings-swap-recording-payload")
	if err := os.WriteFile(filepath.Join(dir, name), payload, 0o640); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	// Apply: enable recording + cloud; new manager adopts the untracked file
	// and uploads it to the local rclone destination, then deletes the local copy.
	enabled := recsettings.Settings{
		Enabled: true, MaxTotalGB: 10, Concurrency: 1, MaxAttempts: 5, RcloneBin: rcloneBin,
		CloudEnabled: true, CloudRemote: dest, KeepLocal: false,
		SegmentMinutes: 10, SegmentSizeMB: 512,
	}
	if err := rr.Apply(enabled); err != nil {
		t.Fatalf("Apply enable: %v", err)
	}
	if !recorder.Enabled() || !rr.CurrentUploads().Enabled() {
		t.Fatalf("runtime not enabled: recorder=%v cloud=%v", recorder.Enabled(), rr.CurrentUploads().Enabled())
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, statErr := os.Stat(filepath.Join(dir, name))
		if _, destErr := os.Stat(filepath.Join(dest, name)); destErr == nil && os.IsNotExist(statErr) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("uploaded file did not appear in destination / local copy not removed")
		}
		time.Sleep(25 * time.Millisecond)
	}
	got, err := os.ReadFile(filepath.Join(dest, name))
	if err != nil || string(got) != string(payload) {
		t.Fatalf("destination content mismatch: %q err=%v", got, err)
	}
	row, err := database.GetRecordingUploadByFilename(context.Background(), name)
	if err != nil || row.State != db.RecordingUploadUploaded || !row.LocalDeleted {
		t.Fatalf("upload row = %+v err=%v", row, err)
	}

	// Disable cloud upload only: recording stays enabled, manager is disabled.
	cloudOff := enabled
	cloudOff.CloudEnabled = false
	if err := rr.Apply(cloudOff); err != nil {
		t.Fatalf("Apply cloud off: %v", err)
	}
	if !recorder.Enabled() || rr.CurrentUploads().Enabled() {
		t.Fatalf("cloud off state: recorder=%v cloud=%v", recorder.Enabled(), rr.CurrentUploads().Enabled())
	}

	// Disable recording too.
	allOff := cloudOff
	allOff.Enabled = false
	if err := rr.Apply(allOff); err != nil {
		t.Fatalf("Apply all off: %v", err)
	}
	if recorder.Enabled() || rr.CurrentUploads().Enabled() {
		t.Fatalf("all off state: recorder=%v cloud=%v", recorder.Enabled(), rr.CurrentUploads().Enabled())
	}

	// After Close the runtime rejects further settings changes.
	recorder.Close()
	rr.Close()
	if err := rr.Apply(enabled); err == nil {
		t.Fatal("Apply after Close succeeded")
	}
}
