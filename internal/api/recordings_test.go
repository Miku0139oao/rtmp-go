package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/recordupload"
)

func createRecordingKey(t *testing.T, e *testEnv, userID int64, key, title string) *db.StreamKey {
	t.Helper()
	k, err := e.db.CreateStreamKey(context.Background(), userID, "live", key, title, true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey %s: %v", key, err)
	}
	return k
}

func insertRecordingUpload(t *testing.T, e *testEnv, user *db.User, key *db.StreamKey, filename, state string) *db.RecordingUpload {
	t.Helper()
	ts := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	row := &db.RecordingUpload{
		StreamKeyID: key.ID, UserID: user.ID, Username: user.Username, StreamKeyTitle: key.Title, AppName: key.AppName,
		StreamID: 3, Filename: filename, SizeBytes: 4096, StartedAt: ts, EndedAt: ts.Add(2 * time.Minute),
		State: state, RemotePath: "gdrive:recordings/" + filename, Attempts: 1, CreatedAt: ts,
	}
	if state == db.RecordingUploadUploaded {
		up := ts.Add(3 * time.Minute)
		row.UploadedAt = &up
	}
	if err := e.db.CreateRecordingUpload(context.Background(), row); err != nil {
		t.Fatalf("CreateRecordingUpload: %v", err)
	}
	return row
}

func TestRecordingsListPermissionsCountsAndPagination(t *testing.T) {
	e := newTestEnv(t)
	aliceKey := createRecordingKey(t, e, e.alice.ID, "sk_alice_rec_list", "Alice Show")
	bobKey := createRecordingKey(t, e, e.bob.ID, "sk_bob_rec_list", "Bob Show")
	alicePending := insertRecordingUpload(t, e, e.alice, aliceKey, "key1_20261226-080000Z_s3_aaaa0001.flv", db.RecordingUploadPending)
	insertRecordingUpload(t, e, e.alice, aliceKey, "key1_20261226-080000Z_s3_bbbb0001.flv", db.RecordingUploadUploaded)
	bobFailed := insertRecordingUpload(t, e, e.bob, bobKey, "key2_20261226-080000Z_s3_cccc0001.flv", db.RecordingUploadFailed)

	// Unauthenticated requests are rejected.
	if status, _, _ := e.do("GET", "/api/v1/recordings", "", nil); status != 401 {
		t.Fatalf("unauthenticated list status = %d, want 401", status)
	}

	// Normal user sees only their own rows, counts, and no remote path.
	status, body, _ := e.do("GET", "/api/v1/recordings", e.aliceTok, nil)
	if status != 200 {
		t.Fatalf("alice list status = %d body=%v", status, body)
	}
	recs, ok := body["recordings"].([]any)
	if !ok || len(recs) != 2 {
		t.Fatalf("alice recordings = %v, want 2", body["recordings"])
	}
	if total := num(t, body, "total"); total != 2 {
		t.Fatalf("alice total = %v, want 2", total)
	}
	if limit := num(t, body, "limit"); limit != 50 {
		t.Fatalf("default limit = %v, want 50", limit)
	}
	if offset := num(t, body, "offset"); offset != 0 {
		t.Fatalf("default offset = %v, want 0", offset)
	}
	counts := body["counts"].(map[string]any)
	if counts["pending"] != float64(1) || counts["uploaded"] != float64(1) || counts["failed"] != float64(0) || counts["uploading"] != float64(0) {
		t.Fatalf("alice counts = %v", counts)
	}
	for _, item := range recs {
		rec := item.(map[string]any)
		if _, has := rec["remote_path"]; has {
			t.Fatalf("non-admin response exposed remote_path: %v", rec)
		}
		if rec["username"] != "alice" || rec["stream_key_title"] != "Alice Show" || rec["app_name"] != "live" {
			t.Fatalf("snapshot fields = %v", rec)
		}
	}

	// Admin sees every row, including remote_path.
	status, body, _ = e.do("GET", "/api/v1/recordings", e.adminTok, nil)
	if status != 200 {
		t.Fatalf("admin list status = %d body=%v", status, body)
	}
	recs = body["recordings"].([]any)
	if len(recs) != 3 || num(t, body, "total") != 3 {
		t.Fatalf("admin recordings len=%d total=%v, want 3", len(recs), body["total"])
	}
	adminFirst := recs[0].(map[string]any)
	if !strings.HasPrefix(str(t, adminFirst, "remote_path"), "gdrive:recordings/") {
		t.Fatalf("admin remote_path = %v", adminFirst["remote_path"])
	}
	allCounts := body["counts"].(map[string]any)
	if allCounts["pending"] != float64(1) || allCounts["uploaded"] != float64(1) || allCounts["failed"] != float64(1) {
		t.Fatalf("admin counts = %v", allCounts)
	}

	// State filter narrows rows and total, counts stay owner-wide.
	status, body, _ = e.do("GET", "/api/v1/recordings?state=uploaded", e.aliceTok, nil)
	if status != 200 || num(t, body, "total") != 1 || len(body["recordings"].([]any)) != 1 {
		t.Fatalf("state filter status=%d body=%v", status, body)
	}
	if counts := body["counts"].(map[string]any); counts["pending"] != float64(1) || counts["uploaded"] != float64(1) {
		t.Fatalf("state filtered counts = %v", counts)
	}

	// Pagination, newest first.
	status, body, _ = e.do("GET", "/api/v1/recordings?limit=1&offset=1", e.aliceTok, nil)
	if status != 200 || num(t, body, "total") != 2 || num(t, body, "limit") != 1 || num(t, body, "offset") != 1 {
		t.Fatalf("paged list status=%d body=%v", status, body)
	}
	paged := body["recordings"].([]any)
	if len(paged) != 1 || int64(paged[0].(map[string]any)["id"].(float64)) != alicePending.ID {
		t.Fatalf("paged rows = %v, want the second-newest (pending) row %d", paged, alicePending.ID)
	}

	// Empty result is [] rather than null.
	raw, resp := e.doRaw("GET", "/api/v1/recordings?state=uploading", e.aliceTok, nil)
	if resp.status != 200 || !strings.Contains(string(raw), `"recordings":[]`) {
		t.Fatalf("empty list raw = %s status=%d", raw, resp.status)
	}

	// Invalid parameters.
	for _, path := range []string{
		"/api/v1/recordings?state=bogus",
		"/api/v1/recordings?limit=0",
		"/api/v1/recordings?limit=201",
		"/api/v1/recordings?limit=abc",
		"/api/v1/recordings?offset=-1",
	} {
		if status, _, _ := e.do("GET", path, e.aliceTok, nil); status != 400 {
			t.Fatalf("GET %s status = %d, want 400", path, status)
		}
	}

	// Bob only sees his own row.
	_, body, _ = e.do("GET", "/api/v1/recordings", e.bobTok, nil)
	bobRecs := body["recordings"].([]any)
	if len(bobRecs) != 1 || int64(bobRecs[0].(map[string]any)["id"].(float64)) != bobFailed.ID {
		t.Fatalf("bob recordings = %v", body["recordings"])
	}
}

func writeTestFile(path string, size int) error {
	return os.WriteFile(path, []byte(strings.Repeat("x", size)), 0o640)
}

type apiFakeRunner struct {
	fn func(ctx context.Context, args []string) (int, string, error)
}

func (f *apiFakeRunner) Run(ctx context.Context, args []string) (int, string, error) {
	if f.fn != nil {
		return f.fn(ctx, args)
	}
	return 0, "", nil
}

func newAPIUploadManager(t *testing.T, e *testEnv, dir string, runner *apiFakeRunner) *recordupload.Manager {
	t.Helper()
	m, err := recordupload.NewManager(e.db, recordupload.Options{
		Enabled:        true,
		Dir:            dir,
		Remote:         "gdrive:recordings",
		RcloneBin:      "rclone",
		KeepLocal:      false,
		Concurrency:    1,
		MaxAttempts:    7,
		RetryBase:      10 * time.Millisecond,
		Run:            runner.Run,
		OnLocalRemoved: func(string, int64) {},
	})
	if err != nil {
		t.Fatalf("recordupload.NewManager: %v", err)
	}
	t.Cleanup(m.Close)
	e.router.uploads = m
	return m
}

func waitAPIUploadState(t *testing.T, e *testEnv, id int64, want string) *db.RecordingUpload {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		row, err := e.db.GetRecordingUpload(context.Background(), id)
		if err == nil && row.State == want {
			return row
		}
		if time.Now().After(deadline) {
			t.Fatalf("upload %d did not reach state %s (last=%+v err=%v)", id, want, row, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRetryRecordingPermissionsStatesAndAudit(t *testing.T) {
	e := newTestEnv(t)
	dir := t.TempDir()
	runner := &apiFakeRunner{}
	newAPIUploadManager(t, e, dir, runner)
	aliceKey := createRecordingKey(t, e, e.alice.ID, "sk_alice_retry_key", "Alice Retry")
	bobKey := createRecordingKey(t, e, e.bob.ID, "sk_bob_retry_key", "Bob Retry")

	aliceRow := insertRecordingUpload(t, e, e.alice, aliceKey, "key1_20261226-080000Z_s3_aaaa0001.flv", db.RecordingUploadFailed)
	if err := writeTestFile(filepath.Join(dir, aliceRow.Filename), 4096); err != nil {
		t.Fatalf("write local file: %v", err)
	}
	// A failed row whose local file no longer exists.
	missingRow := insertRecordingUpload(t, e, e.alice, aliceKey, "key1_20261226-080000Z_s3_miss0001.flv", db.RecordingUploadFailed)
	bobRow := insertRecordingUpload(t, e, e.bob, bobKey, "key2_20261226-080000Z_s3_bbbb0001.flv", db.RecordingUploadFailed)
	if err := writeTestFile(filepath.Join(dir, bobRow.Filename), 4096); err != nil {
		t.Fatalf("write bob local file: %v", err)
	}

	// Non-owner gets 404 and cannot tell the row exists; state is unchanged.
	status, body, _ := e.do("POST", "/api/v1/recordings/"+itoa(aliceRow.ID)+"/retry", e.bobTok, nil)
	if status != 404 {
		t.Fatalf("bob retry alice row status = %d body=%v, want 404", status, body)
	}
	if row, _ := e.db.GetRecordingUpload(context.Background(), aliceRow.ID); row.State != db.RecordingUploadFailed {
		t.Fatalf("row state changed after unauthorized retry: %q", row.State)
	}

	// Invalid/unknown ids.
	if status, _, _ := e.do("POST", "/api/v1/recordings/abc/retry", e.aliceTok, nil); status != 400 {
		t.Fatalf("invalid id status = %d, want 400", status)
	}
	if status, _, _ := e.do("POST", "/api/v1/recordings/999999/retry", e.aliceTok, nil); status != 404 {
		t.Fatalf("unknown id status = %d, want 404", status)
	}

	// Missing local file is a 409 and the row stays failed.
	status, body, _ = e.do("POST", "/api/v1/recordings/"+itoa(missingRow.ID)+"/retry", e.aliceTok, nil)
	if status != 409 || !strings.Contains(str(t, body, "error"), "local recording file is missing") {
		t.Fatalf("missing file retry status=%d body=%v", status, body)
	}
	if row, _ := e.db.GetRecordingUpload(context.Background(), missingRow.ID); row.State != db.RecordingUploadFailed {
		t.Fatalf("missing-file row state = %q, want failed", row.State)
	}

	// Owner retries the failed row: 200 pending, remote path hidden, audit entry written.
	status, body, _ = e.do("POST", "/api/v1/recordings/"+itoa(aliceRow.ID)+"/retry", e.aliceTok, nil)
	if status != 200 {
		t.Fatalf("alice retry status = %d body=%v", status, body)
	}
	rec := body["recording"].(map[string]any)
	if rec["state"] != "pending" || num(t, rec, "attempts") != 0 {
		t.Fatalf("retry response recording = %v", rec)
	}
	if _, has := rec["remote_path"]; has {
		t.Fatalf("non-admin retry response exposed remote_path: %v", rec)
	}
	uploaded := waitAPIUploadState(t, e, aliceRow.ID, db.RecordingUploadUploaded)
	if !uploaded.LocalDeleted {
		t.Fatalf("retried upload row not local-deleted: %+v", uploaded)
	}

	// Already uploaded: 409.
	status, body, _ = e.do("POST", "/api/v1/recordings/"+itoa(aliceRow.ID)+"/retry", e.aliceTok, nil)
	if status != 409 || !strings.Contains(str(t, body, "error"), "only failed uploads can be retried") {
		t.Fatalf("retry uploaded status=%d body=%v", status, body)
	}

	// Admin may retry another user's row and sees remote_path in the response.
	status, body, _ = e.do("POST", "/api/v1/recordings/"+itoa(bobRow.ID)+"/retry", e.adminTok, nil)
	if status != 200 {
		t.Fatalf("admin retry bob status = %d body=%v", status, body)
	}
	adminRec := body["recording"].(map[string]any)
	if !strings.HasPrefix(str(t, adminRec, "remote_path"), "gdrive:recordings/") {
		t.Fatalf("admin retry response missing remote_path: %v", adminRec)
	}
	waitAPIUploadState(t, e, bobRow.ID, db.RecordingUploadUploaded)

	// Audit entries exist with sanitized detail only.
	entries, total, err := e.db.ListAuditLogs(context.Background(), db.AuditQuery{Action: "recording.upload_retry", Limit: 50})
	if err != nil || total < 2 {
		t.Fatalf("audit entries total=%d err=%v, want >=2", total, err)
	}
	var success *db.AuditLog
	for i := range entries {
		if entries[i].Result == db.AuditResultSuccess && entries[i].TargetID == itoa(aliceRow.ID) {
			success = &entries[i]
			break
		}
	}
	if success == nil {
		t.Fatalf("no successful recording.upload_retry audit entry: %+v", entries)
	}
	if success.TargetType != "recording" || success.TargetName != aliceRow.Filename || success.TargetID != itoa(aliceRow.ID) {
		t.Fatalf("audit target = %+v", success)
	}
	if _, has := success.Detail["filename"]; !has {
		t.Fatalf("audit detail missing filename: %v", success.Detail)
	}
	for _, forbidden := range []string{"stream_key_id", "remote_path", "error", "gdrive"} {
		for k, v := range success.Detail {
			if k == forbidden || strings.Contains(strings.ToLower(fmt.Sprint(v)), forbidden) {
				t.Fatalf("audit detail leaked %q: %v", forbidden, success.Detail)
			}
		}
	}

	// When cloud upload is not active the endpoint returns 409.
	e.router.uploads = nil
	missingRow2 := insertRecordingUpload(t, e, e.alice, aliceKey, "key1_20261226-080000Z_s3_miss0002.flv", db.RecordingUploadFailed)
	status, body, _ = e.do("POST", "/api/v1/recordings/"+itoa(missingRow2.ID)+"/retry", e.aliceTok, nil)
	if status != 409 || !strings.Contains(str(t, body, "error"), "cloud recording is not enabled") {
		t.Fatalf("disabled retry status=%d body=%v", status, body)
	}
}

func TestServerInfoCloudRecordingFields(t *testing.T) {
	// Disabled by default.
	e := newTestEnv(t)
	status, body, _ := e.do("GET", "/api/v1/server-info", e.aliceTok, nil)
	if status != 200 || body["record_cloud_enabled"] != false {
		t.Fatalf("disabled server-info status=%d body=%v", status, body)
	}
	for _, k := range []string{"record_cloud_remote", "record_cloud_keep_local", "record_cloud_max_attempts"} {
		if _, has := body[k]; has {
			t.Fatalf("disabled server-info exposed %s: %v", k, body)
		}
	}

	// Enabled with KeepLocal and custom MaxAttempts.
	e2 := newTestEnv(t)
	m, err := recordupload.NewManager(e2.db, recordupload.Options{
		Enabled:        true,
		Dir:            t.TempDir(),
		Remote:         "gdrive:recordings",
		RcloneBin:      "rclone",
		KeepLocal:      true,
		MaxAttempts:    7,
		Concurrency:    1,
		RetryBase:      10 * time.Millisecond,
		Run:            (&apiFakeRunner{}).Run,
		OnLocalRemoved: func(string, int64) {},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(m.Close)
	e2.router.uploads = m

	// Admin sees the destination.
	status, body, _ = e2.do("GET", "/api/v1/server-info", e2.adminTok, nil)
	if status != 200 {
		t.Fatalf("admin server-info status = %d", status)
	}
	if body["record_cloud_enabled"] != true || body["record_cloud_remote"] != "gdrive:recordings" ||
		body["record_cloud_keep_local"] != true || num(t, body, "record_cloud_max_attempts") != 7 {
		t.Fatalf("admin cloud server-info = %v", body)
	}

	// Normal users get the non-secret settings but never the remote.
	status, body, _ = e2.do("GET", "/api/v1/server-info", e2.aliceTok, nil)
	if status != 200 || body["record_cloud_enabled"] != true || body["record_cloud_keep_local"] != true || num(t, body, "record_cloud_max_attempts") != 7 {
		t.Fatalf("user cloud server-info = %v", body)
	}
	if _, has := body["record_cloud_remote"]; has {
		t.Fatalf("user server-info exposed record_cloud_remote: %v", body)
	}
}
