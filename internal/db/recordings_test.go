package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRecordingUploadsLifecycle(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	u, err := d.CreateUser(ctx, "alice", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	u2, err := d.CreateUser(ctx, "bob", "hash", RoleUser)
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	k1, err := d.CreateStreamKey(ctx, u.ID, "live", "sk_alice_upload_key", "Alice Show", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	k2, err := d.CreateStreamKey(ctx, u2.ID, "live", "sk_bob_upload_key", "Bob Show", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey bob: %v", err)
	}
	ts := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	mk := func(key *StreamKey, user *User, name, state string) *RecordingUpload {
		row := &RecordingUpload{
			StreamKeyID: key.ID, UserID: user.ID, Username: user.Username, StreamKeyTitle: key.Title, AppName: key.AppName,
			StreamID: 9, Filename: name, SizeBytes: 1234, StartedAt: ts, EndedAt: ts.Add(time.Minute),
			State: state, RemotePath: "gdrive:recordings/" + name, CreatedAt: ts,
		}
		if err := d.CreateRecordingUpload(ctx, row); err != nil {
			t.Fatalf("CreateRecordingUpload %s: %v", name, err)
		}
		return row
	}
	alicePending := mk(k1, u, "key1_20261226-070000Z_s9_aaaa0001.flv", RecordingUploadPending)
	aliceUploaded := mk(k1, u, "key1_20261226-070000Z_s9_bbbb0001.flv", RecordingUploadUploaded)
	bobFailed := mk(k2, u2, "key2_20261226-070000Z_s9_cccc0001.flv", RecordingUploadFailed)
	if bobFailed.ID == 0 {
		t.Fatal("bob upload row id not assigned")
	}

	// Duplicate filename is rejected.
	dup := &RecordingUpload{StreamKeyID: k1.ID, UserID: u.ID, Filename: alicePending.Filename, StartedAt: ts, EndedAt: ts, State: RecordingUploadPending}
	if err := d.CreateRecordingUpload(ctx, dup); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate filename err = %v, want ErrConflict", err)
	}

	got, err := d.GetRecordingUpload(ctx, alicePending.ID)
	if err != nil {
		t.Fatalf("GetRecordingUpload: %v", err)
	}
	if got.Username != "alice" || got.StreamKeyTitle != "Alice Show" || got.AppName != "live" || got.SizeBytes != 1234 || got.CreatedAt.IsZero() {
		t.Fatalf("GetRecordingUpload = %+v", got)
	}

	// Update mutable state.
	up := time.Date(2026, 12, 26, 7, 2, 0, 0, time.UTC)
	got.State = RecordingUploadFailed
	got.Attempts = 3
	got.Error = "boom"
	got.UploadedAt = &up
	got.LocalDeleted = true
	if err := d.UpdateRecordingUpload(ctx, got); err != nil {
		t.Fatalf("UpdateRecordingUpload: %v", err)
	}
	got2, _ := d.GetRecordingUpload(ctx, got.ID)
	if got2.State != RecordingUploadFailed || got2.Attempts != 3 || got2.Error != "boom" || got2.UploadedAt == nil || !got2.UploadedAt.Equal(up) || !got2.LocalDeleted {
		t.Fatalf("updated row = %+v", got2)
	}

	// Atomic failed -> pending retry transition only claims failed rows once.
	claimed, err := d.ResetRecordingUploadForRetry(ctx, got.ID)
	if err != nil || !claimed {
		t.Fatalf("ResetRecordingUploadForRetry = %v, %v; want true, nil", claimed, err)
	}
	claimed, err = d.ResetRecordingUploadForRetry(ctx, got.ID)
	if err != nil || claimed {
		t.Fatalf("second ResetRecordingUploadForRetry = %v, %v; want false, nil", claimed, err)
	}
	got3, _ := d.GetRecordingUpload(ctx, got.ID)
	if got3.State != RecordingUploadPending || got3.Attempts != 0 || got3.Error != "" || got3.UploadedAt != nil || got3.LocalDeleted {
		t.Fatalf("row after reset = %+v", got3)
	}

	// List with owner filter and state filter; admin sees all.
	rows, total, err := d.ListRecordingUploads(ctx, RecordingUploadQuery{OwnerID: u.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListRecordingUploads owner: %v", err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("owner list total=%d len=%d, want 2/2", total, len(rows))
	}
	if rows[0].ID <= rows[1].ID {
		t.Fatalf("list not newest first: %d then %d", rows[0].ID, rows[1].ID)
	}
	for _, r := range rows {
		if r.UserID != u.ID {
			t.Fatalf("owner list leaked row: %+v", r)
		}
	}
	rows, total, err = d.ListRecordingUploads(ctx, RecordingUploadQuery{OwnerID: u.ID, State: RecordingUploadUploaded, Limit: 50})
	if err != nil {
		t.Fatalf("ListRecordingUploads state: %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].ID != aliceUploaded.ID {
		t.Fatalf("state filter rows=%+v total=%d", rows, total)
	}
	rows, total, err = d.ListRecordingUploads(ctx, RecordingUploadQuery{Limit: 2, Offset: 1})
	if err != nil {
		t.Fatalf("ListRecordingUploads page: %v", err)
	}
	if total != 3 || len(rows) != 2 || rows[0].ID != aliceUploaded.ID || rows[1].ID != alicePending.ID {
		t.Fatalf("paged list total=%d rows=%+v", total, rows)
	}

	counts, err := d.RecordingUploadCounts(ctx, u.ID)
	if err != nil {
		t.Fatalf("RecordingUploadCounts: %v", err)
	}
	if counts[RecordingUploadPending] != 1 || counts[RecordingUploadUploaded] != 1 || counts[RecordingUploadFailed] != 0 || counts[RecordingUploadUploading] != 0 || len(counts) != 4 {
		t.Fatalf("counts owner = %v", counts)
	}
	allCounts, err := d.RecordingUploadCounts(ctx, 0)
	if err != nil || allCounts[RecordingUploadPending] != 1 || allCounts[RecordingUploadUploaded] != 1 || allCounts[RecordingUploadFailed] != 1 {
		t.Fatalf("counts all = %v err=%v", allCounts, err)
	}

	// Pending/uploading listing for startup recovery.
	pending, err := d.ListPendingRecordingUploads(ctx)
	if err != nil {
		t.Fatalf("ListPendingRecordingUploads: %v", err)
	}
	if len(pending) != 1 || pending[0].ID != alicePending.ID {
		t.Fatalf("pending rows = %+v", pending)
	}

	// Uploaded rows with a local file left for cleanup.
	localLeft, err := d.ListUploadedLocalRecordingUploads(ctx)
	if err != nil {
		t.Fatalf("ListUploadedLocalRecordingUploads: %v", err)
	}
	if len(localLeft) != 1 || localLeft[0].ID != aliceUploaded.ID {
		t.Fatalf("uploaded local rows = %+v", localLeft)
	}

	names, err := d.RecordingUploadFilenames(ctx)
	if err != nil {
		t.Fatalf("RecordingUploadFilenames: %v", err)
	}
	if len(names) != 3 {
		t.Fatalf("tracked filenames = %v, want 3", names)
	}

	// Deleting the stream key keeps the upload history and snapshots.
	if err := d.DeleteStreamKey(ctx, k1.ID); err != nil {
		t.Fatalf("DeleteStreamKey: %v", err)
	}
	rows, total, err = d.ListRecordingUploads(ctx, RecordingUploadQuery{OwnerID: u.ID, Limit: 50})
	if err != nil || total != 2 || len(rows) != 2 {
		t.Fatalf("history after key delete: total=%d len=%d err=%v", total, len(rows), err)
	}
	kept, err := d.GetRecordingUpload(ctx, alicePending.ID)
	if err != nil || kept.UserID != u.ID || kept.StreamKeyTitle != "Alice Show" {
		t.Fatalf("row after key delete = %+v err=%v", kept, err)
	}
}
