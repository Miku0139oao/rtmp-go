package recordupload

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/record"
)

type fakeRunner struct {
	mu      sync.Mutex
	calls   [][]string
	fn      func(ctx context.Context, args []string) (int, string, error)
	started chan []string
}

func (f *fakeRunner) Run(ctx context.Context, args []string) (int, string, error) {
	cp := append([]string(nil), args...)
	f.mu.Lock()
	f.calls = append(f.calls, cp)
	fn := f.fn
	f.mu.Unlock()
	if f.started != nil {
		select {
		case f.started <- cp:
		default:
		}
	}
	if fn != nil {
		return fn(ctx, args)
	}
	return 0, "", nil
}

func (f *fakeRunner) Calls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.calls))
	for i := range f.calls {
		out[i] = append([]string(nil), f.calls[i]...)
	}
	return out
}

func (f *fakeRunner) SetFn(fn func(ctx context.Context, args []string) (int, string, error)) {
	f.mu.Lock()
	f.fn = fn
	f.mu.Unlock()
}

func waitUpload(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", msg)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func newUploadDB(t *testing.T) (*db.DB, *db.User, *db.StreamKey, string) {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(filepath.Join(t.TempDir(), "upload.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	user, err := database.CreateUser(ctx, "alice", "hash", db.RoleUser)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	key, err := database.CreateStreamKey(ctx, user.ID, "live", "sk_test_unique_key", "My Show", true, true)
	if err != nil {
		t.Fatalf("CreateStreamKey: %v", err)
	}
	return database, user, key, t.TempDir()
}

func writeRecording(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o640); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return p
}

func finalizedFor(dir string, user *db.User, key *db.StreamKey, name string, data []byte) record.Finalized {
	ts := time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)
	return record.Finalized{
		StreamKeyID:    key.ID,
		UserID:         user.ID,
		Username:       user.Username,
		StreamKeyTitle: key.Title,
		AppName:        key.AppName,
		StreamID:       11,
		Filename:       name,
		FullPath:       filepath.Join(dir, name),
		Size:           int64(len(data)),
		StartedAt:      ts,
		EndedAt:        ts.Add(time.Minute),
		State:          record.StateRecording,
	}
}

func listUploads(t *testing.T, d *db.DB) []db.RecordingUpload {
	t.Helper()
	rows, _, err := d.ListRecordingUploads(context.Background(), db.RecordingUploadQuery{Limit: 200})
	if err != nil {
		t.Fatalf("ListRecordingUploads: %v", err)
	}
	return rows
}

func rowByFilename(t *testing.T, d *db.DB, name string) *db.RecordingUpload {
	t.Helper()
	rows := listUploads(t, d)
	for i := range rows {
		if rows[i].Filename == name {
			return &rows[i]
		}
	}
	t.Fatalf("recording upload row for %q not found (rows=%+v)", name, rows)
	return nil
}

func waitRowState(t *testing.T, d *db.DB, name, want string, timeout time.Duration) *db.RecordingUpload {
	t.Helper()
	var row *db.RecordingUpload
	waitUpload(t, timeout, func() bool {
		rows := listUploads(t, d)
		for i := range rows {
			if rows[i].Filename == name {
				row = &rows[i]
				return rows[i].State == want
			}
		}
		return false
	}, "upload row "+name+" state "+want)
	return row
}

func waitRowUploadedDeleted(t *testing.T, d *db.DB, name string, timeout time.Duration) *db.RecordingUpload {
	t.Helper()
	var row *db.RecordingUpload
	waitUpload(t, timeout, func() bool {
		rows := listUploads(t, d)
		for i := range rows {
			if rows[i].Filename == name {
				row = &rows[i]
				return rows[i].State == db.RecordingUploadUploaded && rows[i].LocalDeleted
			}
		}
		return false
	}, "upload row "+name+" uploaded with local_deleted")
	return row
}

func TestUploadSuccessDeletesLocalAndReports(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	data := []byte("FLV-fake-recording-content")
	name := "key1_20261226-050000Z_s11_abcd1234.flv"
	fr := &fakeRunner{}
	var removedMu sync.Mutex
	var removed []string
	var removedSize int64
	m, err := NewManager(database, Options{
		Enabled:     true,
		Dir:         dir,
		Remote:      "gdrive:recordings",
		RcloneBin:   "rclone",
		Concurrency: 2,
		MaxAttempts: 3,
		RetryBase:   10 * time.Millisecond,
		Run:         fr.Run,
		OnLocalRemoved: func(n string, size int64) {
			removedMu.Lock()
			removed = append(removed, n)
			removedSize = size
			removedMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	writeRecording(t, dir, name, data)
	m.Enqueue(finalizedFor(dir, user, key, name, data))
	row := waitRowUploadedDeleted(t, database, name, 2*time.Second)

	if row.SizeBytes != int64(len(data)) || row.UploadedAt == nil || !row.LocalDeleted || row.Error != "" {
		t.Fatalf("uploaded row = %+v", row)
	}
	if row.StreamKeyID != key.ID || row.UserID != user.ID || row.Username != "alice" || row.StreamKeyTitle != "My Show" || row.AppName != "live" || row.StreamID != 11 {
		t.Fatalf("row identity snapshot = %+v", row)
	}
	if row.RemotePath != "gdrive:recordings/"+name {
		t.Fatalf("remote_path = %q", row.RemotePath)
	}
	if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
		t.Fatalf("local file still exists after upload: err=%v", err)
	}
	removedMu.Lock()
	gotRemoved := append([]string(nil), removed...)
	gotSize := removedSize
	removedMu.Unlock()
	if len(gotRemoved) != 1 || gotRemoved[0] != name || gotSize != int64(len(data)) {
		t.Fatalf("OnLocalRemoved = %v size %d", gotRemoved, gotSize)
	}
	if m.IsProtected(name) {
		t.Fatal("uploaded file remained protected")
	}

	calls := fr.Calls()
	if len(calls) != 1 {
		t.Fatalf("rclone calls = %d, want 1", len(calls))
	}
	args := calls[0]
	if len(args) < 4 || args[0] != "copyto" {
		t.Fatalf("rclone args = %v", args)
	}
	sep := -1
	for i, a := range args {
		if a == "--" {
			sep = i
		}
	}
	if sep != len(args)-3 {
		t.Fatalf("-- separator at %d, want %d (args=%v)", sep, len(args)-3, args)
	}
	for _, a := range args[1:sep] {
		if !strings.HasPrefix(a, "--") {
			t.Fatalf("non-flag before -- separator: %q (args=%v)", a, args)
		}
	}
	for _, want := range []string{"--retries=3", "--low-level-retries=10", "--retries-sleep=5s", "--contimeout=30s", "--timeout=5m", "--stats=0", "--log-level=ERROR", "--no-traverse"} {
		if !contains(args, want) {
			t.Fatalf("rclone args missing %s: %v", want, args)
		}
	}
	wantLocal, _ := filepath.Abs(filepath.Join(dir, name))
	if args[sep+1] != wantLocal || args[sep+2] != "gdrive:recordings/"+name {
		t.Fatalf("positional args = %q %q, want %q %q", args[sep+1], args[sep+2], wantLocal, "gdrive:recordings/"+name)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func TestUploadKeepLocalAndArgsWithConfigAndBWLimit(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	data := []byte("keep-local-recording")
	name := "key1_20261226-050000Z_s11_keep0001.flv"
	fr := &fakeRunner{}
	removed := false
	m, err := NewManager(database, Options{
		Enabled:      true,
		Dir:          dir,
		Remote:       "s3:bucket/recordings/",
		RcloneBin:    "rclone",
		RcloneConfig: "/etc/rtmp-relay/rclone.conf",
		BWLimit:      "10M",
		KeepLocal:    true,
		MaxAttempts:  2,
		RetryBase:    10 * time.Millisecond,
		Run:          fr.Run,
		OnLocalRemoved: func(string, int64) {
			removed = true
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	writeRecording(t, dir, name, data)
	m.Enqueue(finalizedFor(dir, user, key, name, data))
	row := waitRowState(t, database, name, db.RecordingUploadUploaded, 2*time.Second)
	if row.LocalDeleted || removed {
		t.Fatalf("KeepLocal row local_deleted=%v callback=%v", row.LocalDeleted, removed)
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Fatalf("KeepLocal removed local file: %v", err)
	}
	if !m.KeepLocal() || m.MaxAttempts() != 2 || m.Destination() != "s3:bucket/recordings/" {
		t.Fatalf("accessors wrong: keep=%v max=%d dest=%q", m.KeepLocal(), m.MaxAttempts(), m.Destination())
	}
	args := fr.Calls()[0]
	if !contains(args, "--config=/etc/rtmp-relay/rclone.conf") || !contains(args, "--bwlimit=10M") {
		t.Fatalf("config/bwlimit missing: %v", args)
	}
	if args[len(args)-1] != "s3:bucket/recordings/"+name {
		t.Fatalf("remote path = %q", args[len(args)-1])
	}
}

func TestUploadRetriesTransientFailureThenSucceeds(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	data := []byte("retry-recording")
	name := "key1_20261226-050000Z_s11_retry001.flv"
	fr := &fakeRunner{}
	var attempts int
	var mu sync.Mutex
	fr.SetFn(func(ctx context.Context, args []string) (int, string, error) {
		mu.Lock()
		attempts++
		n := attempts
		mu.Unlock()
		if n == 1 {
			return 5, "ERROR : connection reset by peer", nil
		}
		return 0, "", nil
	})
	m, err := NewManager(database, Options{
		Enabled:     true,
		Dir:         dir,
		Remote:      "gdrive:recordings",
		RcloneBin:   "rclone",
		MaxAttempts: 3,
		RetryBase:   10 * time.Millisecond,
		Run:         fr.Run,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	writeRecording(t, dir, name, data)
	m.Enqueue(finalizedFor(dir, user, key, name, data))
	row := waitRowUploadedDeleted(t, database, name, 3*time.Second)
	if row.Attempts != 2 || row.Error != "" {
		t.Fatalf("row after retry = attempts %d error %q", row.Attempts, row.Error)
	}
	if calls := fr.Calls(); len(calls) != 2 {
		t.Fatalf("rclone calls = %d, want 2", len(calls))
	}
	if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
		t.Fatalf("local file not deleted after eventual success: %v", err)
	}
}

func TestUploadPermanentFailureSanitizesErrorAndMarksFailed(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	data := []byte("failing-recording")
	name := "key1_20261226-050000Z_s11_fail0001.flv"
	const cfgPath = "/etc/rtmp-relay/rclone.conf"
	fr := &fakeRunner{}
	fr.SetFn(func(ctx context.Context, args []string) (int, string, error) {
		return 5, "\x1b[31mERROR : copy gdrive:recordings/" + name + " failed at " + cfgPath + " dir " + dir +
			" https://user:hunter2@example.invalid/x?token=abc123&secret=xyz789 password=hunter2\x1b[0m\nsecond line", nil
	})
	m, err := NewManager(database, Options{
		Enabled:      true,
		Dir:          dir,
		Remote:       "gdrive:recordings",
		RcloneBin:    "rclone",
		RcloneConfig: cfgPath,
		MaxAttempts:  2,
		RetryBase:    5 * time.Millisecond,
		Run:          fr.Run,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	writeRecording(t, dir, name, data)
	m.Enqueue(finalizedFor(dir, user, key, name, data))
	row := waitRowState(t, database, name, db.RecordingUploadFailed, 3*time.Second)
	if row.Attempts != 2 {
		t.Fatalf("attempts = %d, want 2", row.Attempts)
	}
	if calls := fr.Calls(); len(calls) != 2 {
		t.Fatalf("rclone calls = %d, want 2", len(calls))
	}
	for _, leak := range []string{"gdrive:recordings", cfgPath, dir, "hunter2", "abc123", "xyz789", "\x1b", "\n"} {
		if strings.Contains(row.Error, leak) {
			t.Fatalf("error leaked %q: %q", leak, row.Error)
		}
	}
	for _, placeholder := range []string{"[remote]", "[config]", "[recordings]", "[redacted]"} {
		if !strings.Contains(row.Error, placeholder) {
			t.Fatalf("error missing placeholder %s: %q", placeholder, row.Error)
		}
	}
	if len([]rune(row.Error)) > maxErrorRunes {
		t.Fatalf("error not bounded: %d runes", len([]rune(row.Error)))
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Fatalf("failed upload must keep local file: %v", err)
	}
	if m.IsProtected(name) {
		t.Fatal("permanently failed upload remained protected")
	}
}

func TestUploadPermanentExitCodeFailsImmediately(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	data := []byte("bad-config-recording")
	name := "key1_20261226-050000Z_s11_perm0001.flv"
	fr := &fakeRunner{}
	fr.SetFn(func(ctx context.Context, args []string) (int, string, error) {
		return 1, "Command copyto needs 2 arguments", nil
	})
	m, err := NewManager(database, Options{
		Enabled:     true,
		Dir:         dir,
		Remote:      "gdrive:recordings",
		RcloneBin:   "rclone",
		MaxAttempts: 5,
		RetryBase:   5 * time.Millisecond,
		Run:         fr.Run,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	writeRecording(t, dir, name, data)
	m.Enqueue(finalizedFor(dir, user, key, name, data))
	row := waitRowState(t, database, name, db.RecordingUploadFailed, 2*time.Second)
	if row.Attempts != 1 || !strings.Contains(row.Error, "code 1") {
		t.Fatalf("row = attempts %d error %q", row.Attempts, row.Error)
	}
	if calls := fr.Calls(); len(calls) != 1 {
		t.Fatalf("permanent error was retried: %d calls", len(calls))
	}
}

func TestUploadRetryAPI(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	data := []byte("manual-retry-recording")
	name := "key1_20261226-050000Z_s11_man00001.flv"
	fr := &fakeRunner{}
	fr.SetFn(func(ctx context.Context, args []string) (int, string, error) {
		return 5, "temporary error", nil
	})
	m, err := NewManager(database, Options{
		Enabled:     true,
		Dir:         dir,
		Remote:      "gdrive:recordings",
		RcloneBin:   "rclone",
		MaxAttempts: 1,
		RetryBase:   5 * time.Millisecond,
		Run:         fr.Run,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	writeRecording(t, dir, name, data)
	m.Enqueue(finalizedFor(dir, user, key, name, data))
	row := waitRowState(t, database, name, db.RecordingUploadFailed, 2*time.Second)

	// Missing local file: retry is rejected and the row stays failed.
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := m.Retry(context.Background(), row.ID); !errors.Is(err, ErrLocalMissing) {
		t.Fatalf("Retry with missing local file = %v, want ErrLocalMissing", err)
	}
	if got := rowByFilename(t, database, name); got.State != db.RecordingUploadFailed {
		t.Fatalf("state after missing-file retry = %q, want failed", got.State)
	}

	// Restore the file and retry while rclone now succeeds.
	writeRecording(t, dir, name, data)
	fr.SetFn(nil)
	fr.SetFn(func(ctx context.Context, args []string) (int, string, error) { return 0, "", nil })
	retried, err := m.Retry(context.Background(), row.ID)
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if retried.ID != row.ID {
		t.Fatalf("retry returned row id %d, want %d", retried.ID, row.ID)
	}
	got := waitRowUploadedDeleted(t, database, name, 2*time.Second)
	if got.Attempts != 1 || got.LocalDeleted != true {
		t.Fatalf("row after manual retry = %+v", got)
	}
	if calls := fr.Calls(); len(calls) != 2 {
		t.Fatalf("rclone calls = %d, want 2 (initial failure + manual retry)", len(calls))
	}
	if _, err := m.Retry(context.Background(), row.ID); !errors.Is(err, ErrNotRetryable) {
		t.Fatalf("Retry on uploaded row = %v, want ErrNotRetryable", err)
	}
}

func TestUploadStartupRecoveryAndReconcile(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	ctx := context.Background()
	ts := time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC)
	mkFile := func(name string, data []byte) {
		writeRecording(t, dir, name, data)
	}
	mkRow := func(name string, state string, withFile bool, data []byte, localDeleted bool) *db.RecordingUpload {
		if withFile {
			mkFile(name, data)
		}
		up := (*time.Time)(nil)
		if state == db.RecordingUploadUploaded {
			u := ts.Add(time.Minute)
			up = &u
		}
		row := &db.RecordingUpload{
			StreamKeyID: key.ID, UserID: user.ID, Username: user.Username, StreamKeyTitle: key.Title, AppName: key.AppName,
			StreamID: 5, Filename: name, SizeBytes: int64(len(data)), StartedAt: ts, EndedAt: ts.Add(time.Minute),
			State: state, RemotePath: "gdrive:recordings/" + name, UploadedAt: up, LocalDeleted: localDeleted, CreatedAt: ts,
		}
		if err := database.CreateRecordingUpload(ctx, row); err != nil {
			t.Fatalf("create row %s: %v", name, err)
		}
		return row
	}
	pendingName := "key1_20261226-060000Z_s5_pend0001.flv"
	uploadingName := "key1_20261226-060000Z_s5_upl00001.flv"
	missingName := "key1_20261226-060000Z_s5_miss0001.flv"
	uploadedLocalName := "key1_20261226-060000Z_s5_done0001.flv"
	failedName := "key1_20261226-060000Z_s5_fail0001.flv"
	orphanName := "key1_20261226-060000Z_s5_orph0001.flv"
	pendingRow := mkRow(pendingName, db.RecordingUploadPending, true, []byte("pending-data"), false)
	uploadingRow := mkRow(uploadingName, db.RecordingUploadUploading, true, []byte("uploading-data"), false)
	missingRow := mkRow(missingName, db.RecordingUploadPending, false, []byte("missing-data"), false)
	uploadedLocalRow := mkRow(uploadedLocalName, db.RecordingUploadUploaded, true, []byte("uploaded-local-data"), false)
	failedRow := mkRow(failedName, db.RecordingUploadFailed, true, []byte("failed-data"), false)
	mkFile(orphanName, []byte("orphan-data"))

	fr := &fakeRunner{}
	m, err := NewManager(database, Options{
		Enabled:     true,
		Dir:         dir,
		Remote:      "gdrive:recordings",
		RcloneBin:   "rclone",
		MaxAttempts: 2,
		RetryBase:   5 * time.Millisecond,
		Run:         fr.Run,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()

	for _, name := range []string{pendingName, uploadingName, orphanName} {
		waitRowUploadedDeleted(t, database, name, 3*time.Second)
	}
	gotMissing := waitRowState(t, database, missingName, db.RecordingUploadFailed, 2*time.Second)
	if !strings.Contains(gotMissing.Error, "local recording file is missing") {
		t.Fatalf("missing row error = %q", gotMissing.Error)
	}
	gotUploadedLocal := rowByFilename(t, database, uploadedLocalName)
	if !gotUploadedLocal.LocalDeleted || gotUploadedLocal.State != db.RecordingUploadUploaded {
		t.Fatalf("already uploaded row was not local-cleaned: %+v", gotUploadedLocal)
	}
	if _, err := os.Stat(filepath.Join(dir, uploadedLocalName)); !os.IsNotExist(err) {
		t.Fatalf("already uploaded local file still exists: %v", err)
	}
	gotFailed := rowByFilename(t, database, failedName)
	if gotFailed.State != db.RecordingUploadFailed || gotFailed.ID != failedRow.ID {
		t.Fatalf("failed row changed: %+v", gotFailed)
	}
	if _, err := os.Stat(filepath.Join(dir, failedName)); err != nil {
		t.Fatalf("failed row local file was touched: %v", err)
	}
	for _, name := range []string{pendingName, uploadingName, orphanName, uploadedLocalName} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("local file %s not removed: err=%v", name, err)
		}
	}
	orphan := rowByFilename(t, database, orphanName)
	if orphan.StreamKeyID != key.ID || orphan.UserID != user.ID || orphan.Username != "alice" || orphan.StreamKeyTitle != "My Show" || orphan.AppName != "live" {
		t.Fatalf("orphan row identity = %+v", orphan)
	}
	if pendingRow.ID == 0 || uploadingRow.ID == 0 || missingRow.ID == 0 || uploadedLocalRow.ID == 0 {
		t.Fatalf("fixture ids not set")
	}
	if calls := fr.Calls(); len(calls) != 3 {
		t.Fatalf("rclone calls = %d, want 3 (pending, uploading, orphan)", len(calls))
	}
}

func TestDisabledManagerResetsInterruptedAndProtects(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	ctx := context.Background()
	name := "key1_20261226-060000Z_s5_dis00001.flv"
	writeRecording(t, dir, name, []byte("interrupted"))
	ts := time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC)
	row := &db.RecordingUpload{
		StreamKeyID: key.ID, UserID: user.ID, Username: user.Username, StreamKeyTitle: key.Title, AppName: key.AppName,
		Filename: name, SizeBytes: 11, StartedAt: ts, EndedAt: ts, State: db.RecordingUploadUploading,
		RemotePath: "gdrive:recordings/" + name, Attempts: 1, CreatedAt: ts,
	}
	if err := database.CreateRecordingUpload(ctx, row); err != nil {
		t.Fatalf("create row: %v", err)
	}
	fr := &fakeRunner{}
	m, err := NewManager(database, Options{Enabled: false, Dir: dir, Remote: "gdrive:recordings", Run: fr.Run})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	got := rowByFilename(t, database, name)
	if got.State != db.RecordingUploadPending {
		t.Fatalf("interrupted row state = %q, want pending", got.State)
	}
	if !m.IsProtected(name) {
		t.Fatal("pending row local file is not protected while cloud upload is disabled")
	}
	if len(fr.Calls()) != 0 {
		t.Fatalf("disabled manager ran rclone: %v", fr.Calls())
	}
}

func TestUploadCloseCancelsInFlightAndResumes(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	data := []byte("cancel-recording")
	name := "key1_20261226-050000Z_s11_cancel01.flv"
	started := make(chan []string, 1)
	fr := &fakeRunner{started: started}
	fr.SetFn(func(ctx context.Context, args []string) (int, string, error) {
		<-ctx.Done()
		return 0, "", ctx.Err()
	})
	m, err := NewManager(database, Options{
		Enabled:     true,
		Dir:         dir,
		Remote:      "gdrive:recordings",
		RcloneBin:   "rclone",
		MaxAttempts: 3,
		RetryBase:   5 * time.Millisecond,
		Run:         fr.Run,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	writeRecording(t, dir, name, data)
	m.Enqueue(finalizedFor(dir, user, key, name, data))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("rclone was not started")
	}
	m.Close()
	row := rowByFilename(t, database, name)
	if row.State != db.RecordingUploadPending || row.Attempts != 0 || row.Error != "" || row.LocalDeleted {
		t.Fatalf("row after Close = %+v", row)
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Fatalf("local file removed by canceled upload: %v", err)
	}

	// A restarted manager resumes the pending upload from the local file.
	fr2 := &fakeRunner{}
	m2, err := NewManager(database, Options{
		Enabled:     true,
		Dir:         dir,
		Remote:      "gdrive:recordings",
		RcloneBin:   "rclone",
		MaxAttempts: 3,
		RetryBase:   5 * time.Millisecond,
		Run:         fr2.Run,
	})
	if err != nil {
		t.Fatalf("NewManager 2: %v", err)
	}
	defer m2.Close()
	waitRowUploadedDeleted(t, database, name, 2*time.Second)
	if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
		t.Fatalf("local file not deleted after resumed upload: %v", err)
	}
	if len(fr2.Calls()) != 1 {
		t.Fatalf("resumed rclone calls = %d, want 1", len(fr2.Calls()))
	}
}

func TestUploadValidationAndHelpers(t *testing.T) {
	validRemotes := []string{"gdrive:rtmp-recordings", "s3:bucket/prefix", "gdrive:", "my_remote-1.dir+@ x:path", "/tmp/recordings", `C:\recordings`}
	for _, r := range validRemotes {
		if err := ValidateRemote(r); err != nil {
			t.Errorf("ValidateRemote(%q) = %v, want nil", r, err)
		}
	}
	invalidRemotes := []string{"", "   ", "-remote:path", ":s3,access_key_id=a:bucket", "remote,param=1:path", "remote:../x", "remote:a/../b", "remote:a\nb", "bad/name:path", "remote :path", "bad$name:path"}
	for _, r := range invalidRemotes {
		if err := ValidateRemote(r); err == nil {
			t.Errorf("ValidateRemote(%q) = nil, want error", r)
		}
	}
	validNames := []string{"key1_20261226-050000Z_s11_abcd1234.flv", "key2_old.flv"}
	for _, n := range validNames {
		if err := validateFilename(n); err != nil {
			t.Errorf("validateFilename(%q) = %v", n, err)
		}
	}
	invalidNames := []string{"", ".", "..", "../x.flv", `a\b.flv`, "a/b.flv", "-x.flv", "file.txt", "bad\x00.flv"}
	for _, n := range invalidNames {
		if err := validateFilename(n); err == nil {
			t.Errorf("validateFilename(%q) = nil, want error", n)
		}
	}
	cases := []struct{ base, file, want string }{
		{"gdrive:", "a.flv", "gdrive:a.flv"},
		{"gdrive:dir/", "a.flv", "gdrive:dir/a.flv"},
		{"/tmp/rec/", "a.flv", "/tmp/rec/a.flv"},
		{"s3:bucket", "a.flv", "s3:bucket/a.flv"},
	}
	for _, tc := range cases {
		if got := joinRemote(tc.base, tc.file); got != tc.want {
			t.Errorf("joinRemote(%q,%q) = %q, want %q", tc.base, tc.file, got, tc.want)
		}
	}
	if got := parseKeyID("key42_20261226-050000Z_s1_abcd1234.flv"); got != 42 {
		t.Errorf("parseKeyID = %d, want 42", got)
	}
	if got := parseKeyID("other.flv"); got != 0 {
		t.Errorf("parseKeyID(other) = %d, want 0", got)
	}
}

func TestRcloneEnvExcludesServerSecrets(t *testing.T) {
	t.Setenv("JWT_SECRET", "super-secret-jwt")
	t.Setenv("ADMIN_PASSWORD", "super-secret-admin")
	t.Setenv("RECORD_CLOUD_REMOTE", "gdrive:private")
	t.Setenv("RECORD_DIR", "/var/lib/rtmp-relay/recordings")
	t.Setenv("RCLONE_CONFIG", "/var/lib/rtmp-relay/rclone/rclone.conf")
	t.Setenv("RCLONE_CONFIG_MYS3_TYPE", "s3")
	t.Setenv("PATH", "/usr/bin:/bin")
	env := map[string]string{}
	for _, kv := range rcloneEnv() {
		k, v, _ := strings.Cut(kv, "=")
		env[strings.ToUpper(k)] = v
	}
	for _, forbidden := range []string{"JWT_SECRET", "ADMIN_PASSWORD", "RECORD_CLOUD_REMOTE", "RECORD_DIR"} {
		if _, ok := env[forbidden]; ok {
			t.Errorf("rcloneEnv leaked %s", forbidden)
		}
	}
	if env["RCLONE_CONFIG"] != "/var/lib/rtmp-relay/rclone/rclone.conf" || env["RCLONE_CONFIG_MYS3_TYPE"] != "s3" {
		t.Errorf("rcloneEnv dropped RCLONE_* variables: %v", env)
	}
	if env["PATH"] != "/usr/bin:/bin" {
		t.Errorf("rcloneEnv dropped PATH: %q", env["PATH"])
	}
}

func TestUploadRealRcloneLocalDestination(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone binary not installed")
	}
	database, user, key, dir := newUploadDB(t)
	dest := t.TempDir()
	data := []byte("real-rclone-local-copy-test")
	name := "key1_20261226-050000Z_s11_real0001.flv"
	m, err := NewManager(database, Options{
		Enabled:     true,
		Dir:         dir,
		Remote:      dest,
		RcloneBin:   rcloneBin,
		MaxAttempts: 1,
		RetryBase:   5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	writeRecording(t, dir, name, data)
	m.Enqueue(finalizedFor(dir, user, key, name, data))
	row := waitRowUploadedDeleted(t, database, name, 15*time.Second)
	if !row.LocalDeleted || row.Error != "" {
		t.Fatalf("real rclone upload row = %+v", row)
	}
	got, err := os.ReadFile(filepath.Join(dest, name))
	if err != nil {
		t.Fatalf("read uploaded file: %v", err)
	}
	if string(got) != string(data) {
		t.Fatalf("uploaded content = %q, want %q", got, data)
	}
	if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
		t.Fatalf("local file not deleted after real upload: %v", err)
	}
}

func TestUploadWriteErrorFinalizationRecordsFailedRowWithoutUpload(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	data := []byte("truncated-write-error-segment")
	name := "key1_20261226-060000Z_s12_err00001.flv"
	fr := &fakeRunner{}
	m, err := NewManager(database, Options{
		Enabled:     true,
		Dir:         dir,
		Remote:      "gdrive:recordings",
		RcloneBin:   "rclone",
		MaxAttempts: 3,
		RetryBase:   5 * time.Millisecond,
		Run:         fr.Run,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	writeRecording(t, dir, name, data)
	ev := finalizedFor(dir, user, key, name, data)
	ev.State = record.StateError
	m.Enqueue(ev)
	row := waitRowState(t, database, name, db.RecordingUploadFailed, 2*time.Second)
	if !strings.Contains(row.Error, "write error") {
		t.Fatalf("error = %q, want write error note", row.Error)
	}
	if calls := fr.Calls(); len(calls) != 0 {
		t.Fatalf("write-error segment was uploaded: %d calls", len(calls))
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Fatalf("write-error segment must be kept locally: %v", err)
	}
	if m.IsProtected(name) {
		t.Fatal("write-error segment should not stay protected as a pending upload")
	}
}

func TestUploadRetryUsesCurrentDestination(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	data := []byte("retry-new-destination")
	name := "key1_20261226-061000Z_s13_dest0001.flv"
	fail := &fakeRunner{}
	fail.SetFn(func(ctx context.Context, args []string) (int, string, error) {
		return 5, "network down", nil
	})
	m1, err := NewManager(database, Options{
		Enabled: true, Dir: dir, Remote: "old:recordings", RcloneBin: "rclone",
		MaxAttempts: 1, RetryBase: 5 * time.Millisecond, Run: fail.Run,
	})
	if err != nil {
		t.Fatalf("NewManager 1: %v", err)
	}
	writeRecording(t, dir, name, data)
	m1.Enqueue(finalizedFor(dir, user, key, name, data))
	row := waitRowState(t, database, name, db.RecordingUploadFailed, 2*time.Second)
	if row.RemotePath != "old:recordings/"+name {
		t.Fatalf("stored remote_path = %q", row.RemotePath)
	}
	m1.Close()

	ok := &fakeRunner{}
	ok.SetFn(func(ctx context.Context, args []string) (int, string, error) { return 0, "", nil })
	m2, err := NewManager(database, Options{
		Enabled: true, Dir: dir, Remote: "new:dest", RcloneBin: "rclone",
		MaxAttempts: 1, RetryBase: 5 * time.Millisecond, Run: ok.Run,
	})
	if err != nil {
		t.Fatalf("NewManager 2: %v", err)
	}
	defer m2.Close()
	if _, err := m2.Retry(context.Background(), row.ID); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	got := waitRowUploadedDeleted(t, database, name, 2*time.Second)
	if got.RemotePath != "new:dest/"+name {
		t.Fatalf("remote_path after retry = %q, want current destination", got.RemotePath)
	}
	calls := ok.Calls()
	if len(calls) != 1 || calls[0][len(calls[0])-1] != "new:dest/"+name {
		t.Fatalf("rclone args = %v, want destination new:dest/%s", calls, name)
	}
}

func TestKeepLocalSettingFlipKeepsPreviouslyKeptFiles(t *testing.T) {
	database, user, key, dir := newUploadDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seed := func(name string, keepLocal bool) {
		data := []byte("kept-or-deleted-" + name)
		writeRecording(t, dir, name, data)
		up := now.Add(-time.Hour)
		if err := database.CreateRecordingUpload(ctx, &db.RecordingUpload{
			StreamKeyID: key.ID, UserID: user.ID, Username: user.Username, StreamKeyTitle: key.Title,
			AppName: key.AppName, Filename: name, SizeBytes: int64(len(data)),
			StartedAt: up, EndedAt: up, State: db.RecordingUploadUploaded,
			RemotePath: "gdrive:recordings/" + name, Attempts: 1, UploadedAt: &up,
			LocalDeleted: false, KeepLocal: keepLocal, CreatedAt: up,
		}); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	kept := "key1_20261226-070000Z_s14_keep0001.flv"
	interrupted := "key1_20261226-070100Z_s14_del00001.flv"
	seed(kept, true)
	seed(interrupted, false)

	m, err := NewManager(database, Options{
		Enabled: true, Dir: dir, Remote: "gdrive:recordings", RcloneBin: "rclone",
		KeepLocal: false, Run: (&fakeRunner{}).Run,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	if _, err := os.Stat(filepath.Join(dir, kept)); err != nil {
		t.Fatalf("file uploaded with keep_local=true was deleted after setting flip: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, interrupted)); !os.IsNotExist(err) {
		t.Fatalf("interrupted-delete file still present: %v", err)
	}
	row := rowByFilename(t, database, kept)
	if row.LocalDeleted {
		t.Fatal("kept row marked local_deleted")
	}
}

func TestCleanErrorRedactsCredentialsAndOldRemote(t *testing.T) {
	m, err := NewManager(nil, Options{
		Remote: "gdrive:recordings", RcloneConfig: "/etc/rclone.conf", RcloneBin: "/usr/bin/rclone",
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	msg := `copy gdrive:recordings/x failed; old:base/y; /etc/rclone.conf; /usr/bin/rclone; access_token=abc123 "refresh_token":"r3fr3sh" Authorization: Bearer eyJabc.def api_key=zzz https://user:pw@host/x`
	out := m.cleanError(msg, "old:base", "old")
	for _, leak := range []string{"gdrive", "old:base", "/etc/rclone.conf", "/usr/bin/rclone", "abc123", "r3fr3sh", "eyJabc", "zzz", "user:pw"} {
		if strings.Contains(out, leak) {
			t.Fatalf("cleanError leaked %q: %s", leak, out)
		}
	}
	for _, want := range []string{"[remote]", "[config]", "[rclone]", "[redacted]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("cleanError missing %s: %s", want, out)
		}
	}
}

func TestRcloneConfigWriteValidationAndPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rclone.conf")
	if err := WriteRcloneConfig(path, "[gdrive]\ntype = drive\n"); err != nil {
		t.Fatalf("WriteRcloneConfig: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "[gdrive]\ntype = drive\n" {
		t.Fatalf("content = %q err=%v", got, err)
	}
	// Overwrite replaces atomically.
	if err := WriteRcloneConfig(path, "[s3]\ntype = s3\n"); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "[s3]\ntype = s3\n" {
		t.Fatalf("overwritten content = %q", got)
	}
	badPaths := []string{"", "relative/rclone.conf", "-x.conf", "/tmp/../etc/x.conf", "/tmp/notconf.txt", "/tmp/conf\n.conf", "/tmp/rclone.conf\x00"}
	for _, p := range badPaths {
		if err := ValidateRcloneConfigPath(p); err == nil {
			t.Errorf("ValidateRcloneConfigPath(%q) = nil, want error", p)
		}
	}
	if err := WriteRcloneConfig(path, ""); err == nil {
		t.Fatal("empty content accepted")
	}
	if err := WriteRcloneConfig(path, "   \n"); err == nil {
		t.Fatal("whitespace content accepted")
	}
	if err := WriteRcloneConfig(path, "a\x00b"); err == nil {
		t.Fatal("NUL content accepted")
	}
	if err := WriteRcloneConfig(path, strings.Repeat("x", (256<<10)+1)); err == nil {
		t.Fatal("oversized content accepted")
	}
	missingDir := filepath.Join(dir, "nope", "rclone.conf")
	if err := WriteRcloneConfig(missingDir, "[x]\ntype = local\n"); err == nil {
		t.Fatal("missing parent directory accepted")
	}
	// A failed write must not leave temporary files behind.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestSanitizeMessageAndValidateOptions(t *testing.T) {
	out := SanitizeMessage(`mkdir gdrive:recs failed access_token=abc123 "secret":"zzz" Bearer tok.en https://u:p@host/x`, "gdrive:recs", "/etc/rclone.conf", "/usr/bin/rclone", "/var/lib/rec")
	for _, leak := range []string{"gdrive", "abc123", "zzz", "tok.en", "u:p", "/etc/rclone.conf", "/usr/bin/rclone", "/var/lib/rec"} {
		if strings.Contains(out, leak) {
			t.Fatalf("SanitizeMessage leaked %q: %s", leak, out)
		}
	}
	valid := Options{Enabled: true, Dir: "/x", Remote: "gdrive:recs", RcloneBin: "rclone", RcloneConfig: "/var/lib/rtmp-relay/rclone/rclone.conf", BWLimit: "10M", Concurrency: 1, MaxAttempts: 5}
	if err := ValidateOptions(valid); err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}
	bad := []Options{
		{Remote: "", RcloneBin: "rclone"},
		{Remote: "gdrive:../x", RcloneBin: "rclone"},
		{Remote: "gdrive:recs", RcloneBin: "-x"},
		{Remote: "gdrive:recs", RcloneBin: "rclone", RcloneConfig: "-c"},
		{Remote: "gdrive:recs", RcloneBin: "rclone", BWLimit: "1M\n"},
	}
	for i, o := range bad {
		if err := ValidateOptions(o); err == nil {
			t.Errorf("bad options[%d] accepted: %+v", i, o)
		}
	}
}

func TestVersionAndCheckDestinationRealRclone(t *testing.T) {
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone binary not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ver, err := Version(ctx, bin)
	if err != nil || !strings.Contains(ver, "rclone v") {
		t.Fatalf("Version = %q err=%v", ver, err)
	}
	dest := filepath.Join(t.TempDir(), "cloud-out")
	msg, err := CheckDestination(ctx, dest, bin, "", "")
	if err != nil || msg == "" {
		t.Fatalf("CheckDestination local = %q err=%v", msg, err)
	}
	if st, err := os.Stat(dest); err != nil || !st.IsDir() {
		t.Fatalf("destination directory not created: err=%v", err)
	}
	// Missing binary yields a sanitized error, not a panic.
	if _, err := CheckDestination(ctx, dest, filepath.Join(t.TempDir(), "no-such-rclone"), "", ""); err == nil {
		t.Fatal("missing binary accepted")
	}
}
