// Package recordupload uploads finalized local FLV recordings to any rclone
// remote (Google Drive, S3, WebDAV, OneDrive, ...). rclone is invoked as an
// external CLI process with copyto, so rtmp-relay keeps its pure-Go zero-CGo
// build and supports every rclone backend without bundling cloud SDKs.
//
// A row is persisted in recording_uploads before an upload starts and its
// state is updated after every step, so pending uploads survive restarts and
// are visible in the API/WebUI. Local files are only deleted after rclone
// reports success and the uploaded state was persisted.
package recordupload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/record"
	"rtmp-relay/internal/recsettings"
)

// Errors returned by Retry and validation.
var (
	// ErrDisabled means cloud recording is not active.
	ErrDisabled = errors.New("cloud recording is not enabled")
	// ErrNotRetryable means the upload is not in the failed state.
	ErrNotRetryable = errors.New("only failed uploads can be retried")
	// ErrLocalMissing means the local recording file needed for upload is gone.
	ErrLocalMissing = errors.New("local recording file is missing")
)

const (
	defaultRcloneBin = "rclone"
	defaultRetryBase = 30 * time.Second
	maxRetryDelay    = 30 * time.Minute
	maxErrorRunes    = 500
	queueSize        = 1024
	jobBuffer        = 256
	dbTimeout        = 5 * time.Second
	closeWait        = 12 * time.Second
)

// permanentExitCodes are rclone exit codes that retrying the same command
// cannot fix (syntax/usage/config errors, missing source or remote directory,
// NoRetry/fatal errors, limit reached). Such attempts are marked failed
// immediately instead of burning the retry budget.
var permanentExitCodes = map[int]bool{
	1:  true, // syntax or usage error
	2:  true, // error not otherwise categorised
	3:  true, // directory not found
	4:  true, // file not found
	6:  true, // less serious errors (NoRetry)
	7:  true, // fatal error
	8:  true, // --max-transfer exceeded
	10: true, // --max-duration exceeded
	11: true, // --max-errors exceeded
}

var (
	// credentialRe matches key=value credentials including prefixed names such
	// as access_token=, api_key= or x-amz-signature= and quoted values.
	credentialRe = regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:access_key_id|secret_access_key|access_key|client_secret|refresh_token|access_token|id_token|api_key|token|secret|password|passwd|pass|signature|sig|auth|key))\s*[=:]\s*("[^"]*"|'[^']*'|[^&\s"']+)`)
	// jsonCredentialRe matches JSON-style "token": "value" pairs.
	jsonCredentialRe = regexp.MustCompile(`(?i)"([a-z0-9_-]*(?:token|secret|password|passwd|signature|sig|auth|key))"\s*:\s*"[^"]*"`)
	// bearerRe redacts Authorization headers and OAuth bearer tokens.
	bearerRe  = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[a-z0-9._~+/=-]+`)
	urlUserRe = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/@\s]+@`)
	ansiRe    = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
)

// Options configures the cloud upload manager.
type Options struct {
	Enabled      bool
	Dir          string
	Remote       string
	RcloneBin    string
	RcloneConfig string
	KeepLocal    bool
	Concurrency  int
	MaxAttempts  int
	BWLimit      string
	Logf         func(format string, args ...any)
	// OnLocalRemoved is called after the uploader removed a local recording
	// file (KeepLocal=false and upload succeeded) so the recorder can release
	// the bytes from its total storage accounting.
	OnLocalRemoved func(filename string, size int64)
	// IsActive, when set, reports that filename is currently being written (or
	// finalized) by the recorder. Startup adoption (reconcileDir) skips such
	// files so a runtime manager swap never uploads an in-progress segment; it
	// is called without Manager locks held and must not call back into the
	// Manager.
	IsActive func(filename string) bool

	// Run and RetryBase are test seams. Run executes rclone with args and
	// returns its exit code and combined output; err is only for failures to
	// start the process. When nil, the real rclone binary is executed.
	Run       func(ctx context.Context, args []string) (exitCode int, output string, err error)
	RetryBase time.Duration
	Now       func() time.Time
}

// Manager owns the cloud upload queue and worker pool.
type Manager struct {
	store *db.DB
	opts  Options

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	queue  chan int64
	jobs   chan record.Finalized

	mu        sync.Mutex
	protected map[string]struct{}
	queued    map[int64]struct{}
	active    map[int64]int
	timers    map[*time.Timer]struct{}
	closed    bool
	closeOnce sync.Once
}

// NewManager creates an upload manager. When opts.Enabled is false the manager
// only tracks pending upload rows for retention protection and does not start
// workers or run rclone. An enabled manager with an invalid remote/options
// returns an error so misconfiguration is logged at startup.
func NewManager(store *db.DB, opts Options) (*Manager, error) {
	opts.Dir = strings.TrimSpace(opts.Dir)
	if opts.Dir == "" {
		opts.Dir = "./data/recordings"
	}
	if abs, err := filepath.Abs(opts.Dir); err == nil {
		opts.Dir = abs
	}
	opts.Remote = strings.TrimSpace(opts.Remote)
	opts.RcloneBin = strings.TrimSpace(opts.RcloneBin)
	if opts.RcloneBin == "" {
		opts.RcloneBin = defaultRcloneBin
	}
	opts.RcloneConfig = strings.TrimSpace(opts.RcloneConfig)
	opts.BWLimit = strings.TrimSpace(opts.BWLimit)
	if opts.Concurrency <= 0 {
		opts.Concurrency = 1
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 5
	}
	if opts.RetryBase <= 0 {
		opts.RetryBase = defaultRetryBase
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.Enabled {
		if err := ValidateOptions(opts); err != nil {
			return nil, err
		}
	}
	m := &Manager{
		store:     store,
		opts:      opts,
		protected: make(map[string]struct{}),
		queued:    make(map[int64]struct{}),
		active:    make(map[int64]int),
		timers:    make(map[*time.Timer]struct{}),
	}
	if store == nil {
		return m, nil
	}
	if opts.Enabled {
		ctx, cancel := context.WithCancel(context.Background())
		m.ctx = ctx
		m.cancel = cancel
		m.queue = make(chan int64, queueSize)
		m.jobs = make(chan record.Finalized, jobBuffer)
		// Recovery must populate the protected set before the recorder runs its
		// startup retention sweep (main creates this manager first).
		m.recoverPending()
		m.cleanupUploadedLocal()
		m.reconcileDir()
		m.wg.Add(1)
		go m.dispatcher()
		for i := 0; i < opts.Concurrency; i++ {
			m.wg.Add(1)
			go m.worker()
		}
	} else {
		m.resetInterrupted()
	}
	return m, nil
}

// Enabled reports whether cloud uploading is active.
func (m *Manager) Enabled() bool { return m != nil && m.opts.Enabled }

// Destination returns the configured rclone destination base.
func (m *Manager) Destination() string {
	if m == nil {
		return ""
	}
	return m.opts.Remote
}

// KeepLocal reports whether successful uploads keep the local file.
func (m *Manager) KeepLocal() bool { return m != nil && m.opts.KeepLocal }

// MaxAttempts reports how many upload attempts are configured per file.
func (m *Manager) MaxAttempts() int {
	if m == nil {
		return 0
	}
	return m.opts.MaxAttempts
}

func (m *Manager) logf(format string, args ...any) {
	if m != nil && m.opts.Logf != nil {
		m.opts.Logf(format, args...)
	}
}

// IsProtected reports whether filename must be kept by the recorder retention
// sweeper because its cloud upload is pending or in progress.
func (m *Manager) IsProtected(filename string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.protected[filename]
	return ok
}

func (m *Manager) unprotect(filename string) {
	m.mu.Lock()
	delete(m.protected, filename)
	m.mu.Unlock()
}

// releaseProtection removes the retention protection for filename unless the
// same row is already being processed again or queued for another attempt (a
// concurrent manual Retry can claim the row right after a terminal failure).
// id is the row currently finishing; it is counted in m.active by its worker,
// so more than one active entry means another worker owns the row too.
func (m *Manager) releaseProtection(id int64, filename string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, queued := m.queued[id]
	if m.active[id] > 1 || queued {
		return
	}
	delete(m.protected, filename)
}

// releaseConflictProtection drops protection added by a duplicate Enqueue
// only when no active (pending/uploading) row owns the filename; an active row
// stays protected until its upload reaches a terminal state.
func (m *Manager) releaseConflictProtection(filename string) {
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	row, err := m.store.GetRecordingUploadByFilename(ctx, filename)
	cancel()
	if err == nil && (row.State == db.RecordingUploadPending || row.State == db.RecordingUploadUploading) {
		return
	}
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		// Unknown state: keep protection rather than risk deleting the file.
		return
	}
	m.unprotect(filename)
}

// resetInterrupted resets rows left in the uploading state to pending (even
// while cloud upload is disabled, so the history never shows phantom
// uploading rows) and protects local files of pending rows.
func (m *Manager) resetInterrupted() {
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	rows, err := m.store.ListPendingRecordingUploads(ctx)
	if err != nil {
		m.logf("upload: list pending uploads for protection: %v", err)
		return
	}
	for i := range rows {
		row := &rows[i]
		if row.State == db.RecordingUploadUploading {
			row.State = db.RecordingUploadPending
			if row.Attempts > 0 {
				row.Attempts--
			}
			if err := m.updateRow(row); err != nil {
				m.logf("upload: reset interrupted upload %s: %v", row.Filename, err)
			}
		}
		if validateFilename(row.Filename) == nil {
			m.protected[row.Filename] = struct{}{}
		}
	}
}

// recoverPending prepares persisted uploads for the worker pool: interrupted
// uploads become pending again, rows whose local file vanished are marked
// failed, and every remaining row is protected and queued.
func (m *Manager) recoverPending() {
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	rows, err := m.store.ListPendingRecordingUploads(ctx)
	cancel()
	if err != nil {
		m.logf("upload: list pending uploads at startup: %v", err)
		return
	}
	for i := range rows {
		row := &rows[i]
		if err := validateFilename(row.Filename); err != nil {
			m.markFailed(row, fmt.Sprintf("invalid recording filename: %v", err))
			continue
		}
		if !m.localFileExists(row.Filename) {
			m.markFailed(row, "local recording file is missing")
			continue
		}
		if row.State != db.RecordingUploadPending {
			row.State = db.RecordingUploadPending
			if row.Attempts > 0 {
				row.Attempts--
			}
			if err := m.updateRow(row); err != nil {
				// Still protect and queue the row: process() rewrites the
				// state before the next attempt.
				m.logf("upload: reset interrupted upload %s: %v", row.Filename, err)
			}
		}
		m.protected[row.Filename] = struct{}{}
		m.enqueue(row.ID)
	}
}

// cleanupUploadedLocal removes local files of rows that were uploaded but
// whose local deletion was interrupted (crash between upload and delete) when
// KeepLocal is false. It runs at startup before the recorder scans the
// directory, so storage accounting starts from the remaining files.
func (m *Manager) cleanupUploadedLocal() {
	if m.opts.KeepLocal {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	// Only rows that were uploaded with KeepLocal=false are eligible: rows
	// uploaded while KeepLocal=true keep their local copy even if the setting
	// is later flipped to false (the retention sweeper still expires them).
	rows, err := m.store.ListUploadedLocalRecordingUploads(ctx)
	cancel()
	if err != nil {
		m.logf("upload: list uploaded local files: %v", err)
		return
	}
	for i := range rows {
		row := &rows[i]
		if validateFilename(row.Filename) != nil {
			continue
		}
		path := filepath.Join(m.opts.Dir, row.Filename)
		st, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				row.LocalDeleted = true
				if err := m.updateRow(row); err != nil {
					m.logf("upload: mark %s local_deleted: %v", row.Filename, err)
				}
				if cb := m.opts.OnLocalRemoved; cb != nil {
					cb(row.Filename, row.SizeBytes)
				}
			}
			continue
		}
		if !st.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(path); err != nil {
			m.logf("upload: remove already-uploaded local file %s: %v", row.Filename, err)
			continue
		}
		row.LocalDeleted = true
		if err := m.updateRow(row); err != nil {
			m.logf("upload: persist local_deleted for %s: %v", row.Filename, err)
		}
		if cb := m.opts.OnLocalRemoved; cb != nil {
			cb(row.Filename, row.SizeBytes)
		}
		m.logf("upload: removed already-uploaded local file %s", row.Filename)
	}
}

// reconcileDir adopts untracked *.flv files in the recording directory as
// pending uploads. This covers recordings made before cloud uploading was
// enabled and files whose finalize callback was lost to a crash or DB error.
// NewManager runs before the recorder starts, so no file in Dir is actively
// being written yet.
func (m *Manager) reconcileDir() {
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	known, err := m.store.RecordingUploadFilenames(ctx)
	cancel()
	if err != nil {
		m.logf("upload: list tracked recordings: %v", err)
		return
	}
	entries, err := os.ReadDir(m.opts.Dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			m.logf("upload: scan recording directory: %v", err)
		}
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".flv") {
			continue
		}
		if _, ok := known[name]; ok {
			continue
		}
		if err := validateFilename(name); err != nil {
			m.logf("upload: ignoring unsafe recording file name %q: %v", name, err)
			continue
		}
		if m.opts.IsActive != nil && m.opts.IsActive(name) {
			// Still being written/finalized by the live recorder; its finalize
			// callback enqueues it when the file is closed.
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			continue
		}
		m.adoptUntracked(name, info)
	}
}

// adoptUntracked inserts a pending upload row for an existing local recording
// that has no row yet. Each file gets its own DB timeout and a few retries; if
// it still cannot be recorded the file is protected so the recorder's startup
// retention sweep does not delete an untracked recording (the next start
// adopts it).
func (m *Manager) adoptUntracked(name string, info os.FileInfo) {
	mod := info.ModTime().UTC()
	row := &db.RecordingUpload{
		StreamKeyID: parseKeyID(name),
		Filename:    name,
		SizeBytes:   info.Size(),
		StartedAt:   mod,
		EndedAt:     mod,
		State:       db.RecordingUploadPending,
		RemotePath:  joinRemote(m.opts.Remote, name),
		CreatedAt:   m.opts.Now().UTC(),
	}
	lookupCtx, lookupCancel := context.WithTimeout(context.Background(), dbTimeout)
	if row.StreamKeyID > 0 {
		if key, kerr := m.store.GetStreamKey(lookupCtx, row.StreamKeyID); kerr == nil {
			row.UserID = key.UserID
			row.AppName = key.AppName
			row.StreamKeyTitle = key.Title
			if u, uerr := m.store.GetUserByID(lookupCtx, key.UserID); uerr == nil {
				row.Username = u.Username
			}
		}
	}
	lookupCancel()

	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-m.ctx.Done():
				attempt = 3
				continue
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		createCtx, createCancel := context.WithTimeout(context.Background(), dbTimeout)
		err = m.store.CreateRecordingUpload(createCtx, row)
		createCancel()
		if err == nil || errors.Is(err, db.ErrConflict) {
			break
		}
	}
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			return
		}
		m.logf("upload: adopt untracked recording %s: %v (keeping it protected until next start)", name, err)
		m.mu.Lock()
		m.protected[name] = struct{}{}
		m.mu.Unlock()
		return
	}
	m.mu.Lock()
	m.protected[name] = struct{}{}
	m.mu.Unlock()
	m.enqueue(row.ID)
	m.logf("upload: queued existing local recording %s (%d bytes)", name, row.SizeBytes)
}

// parseKeyID extracts the stream key row id from a generated recording name
// ("key<id>_<timestamp>_s<stream>_<nonce>.flv"). It returns 0 when the name
// does not follow that shape.
func parseKeyID(name string) int64 {
	rest, ok := strings.CutPrefix(name, "key")
	if !ok {
		return 0
	}
	i := strings.IndexByte(rest, '_')
	if i <= 0 {
		return 0
	}
	id, err := strconv.ParseInt(rest[:i], 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func (m *Manager) localFileExists(filename string) bool {
	st, err := os.Lstat(filepath.Join(m.opts.Dir, filename))
	return err == nil && st.Mode().IsRegular()
}

// updateRow persists row state, retrying briefly on transient DB errors.
// Callers keep the local file protected until a terminal update succeeds.
func (m *Manager) updateRow(row *db.RecordingUpload) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
		}
		ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
		err = m.store.UpdateRecordingUpload(ctx, row)
		cancel()
		if err == nil {
			return nil
		}
	}
	return err
}

func (m *Manager) markFailed(row *db.RecordingUpload, msg string) {
	row.State = db.RecordingUploadFailed
	row.Error = m.cleanError(msg, rowErrorExtras(row)...)
	row.UploadedAt = nil
	if err := m.updateRow(row); err != nil {
		m.logf("upload: mark %s failed: %v", row.Filename, err)
	}
	m.releaseProtection(row.ID, row.Filename)
}

// Enqueue accepts a finalized recording (or segment) from the recorder. It
// only validates the name, marks the local file protected and hands the event
// to the dispatcher goroutine that performs the DB insert, so the recording
// goroutine never waits on SQLite.
func (m *Manager) Enqueue(ev record.Finalized) {
	if m == nil || !m.opts.Enabled || m.store == nil || m.ctx == nil {
		return
	}
	if err := validateFilename(ev.Filename); err != nil {
		m.logf("upload: skip finalized recording %q: %v", ev.Filename, err)
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.protected[ev.Filename] = struct{}{}
	m.mu.Unlock()
	select {
	case m.jobs <- ev:
	default:
		// The handoff buffer is full; wait for capacity off the recording
		// goroutine. If the manager closes first, the file stays on disk and
		// is adopted by reconcileDir on the next start.
		go func() {
			select {
			case m.jobs <- ev:
			case <-m.ctx.Done():
				m.unprotect(ev.Filename)
			}
		}()
	}
}

func (m *Manager) dispatcher() {
	defer m.wg.Done()
	for {
		select {
		case ev := <-m.jobs:
			m.persistAndQueue(ev)
		case <-m.ctx.Done():
			// On shutdown persist everything already handed off so the next
			// start picks the rows up as pending instead of scanning orphans.
			for {
				select {
				case ev := <-m.jobs:
					m.persistAndQueue(ev)
				default:
					return
				}
			}
		}
	}
}

func (m *Manager) persistAndQueue(ev record.Finalized) {
	now := m.opts.Now().UTC()
	// A recording finalized after a write error is kept locally for
	// inspection: record a failed history row (so reconcileDir skips it and it
	// is visible in the API) but never upload or delete it automatically.
	writeError := ev.State == record.StateError
	row := &db.RecordingUpload{
		StreamKeyID:    ev.StreamKeyID,
		UserID:         ev.UserID,
		Username:       ev.Username,
		StreamKeyTitle: ev.StreamKeyTitle,
		AppName:        ev.AppName,
		StreamID:       ev.StreamID,
		Filename:       ev.Filename,
		SizeBytes:      ev.Size,
		StartedAt:      ev.StartedAt,
		EndedAt:        ev.EndedAt,
		State:          db.RecordingUploadPending,
		RemotePath:     joinRemote(m.opts.Remote, ev.Filename),
		CreatedAt:      now,
	}
	if writeError {
		row.State = db.RecordingUploadFailed
		row.Error = "recording ended with a write error; local file kept, not uploaded automatically"
	}
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-m.ctx.Done():
				attempt = 4
				continue
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
		err = m.store.CreateRecordingUpload(ctx, row)
		cancel()
		if err == nil || errors.Is(err, db.ErrConflict) {
			break
		}
	}
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			m.logf("upload: recording %s is already tracked", ev.Filename)
			m.releaseConflictProtection(ev.Filename)
			return
		}
		// Keep the file protected so the retention sweeper cannot delete a
		// finalized recording that was never tracked; reconcileDir adopts it
		// on the next start.
		m.logf("upload: persist finalized recording %s: %v (keeping it protected until next start)", ev.Filename, err)
		return
	}
	if writeError {
		m.unprotect(ev.Filename)
		return
	}
	if !m.enqueue(row.ID) {
		m.unprotect(ev.Filename)
	}
}

// enqueue queues a row id without blocking. It returns false when the manager
// is closed. Duplicate ids are ignored while the id is queued or waiting for
// a queue slot.
func (m *Manager) enqueue(id int64) bool {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false
	}
	if _, ok := m.queued[id]; ok {
		m.mu.Unlock()
		return true
	}
	m.queued[id] = struct{}{}
	m.mu.Unlock()
	select {
	case m.queue <- id:
	default:
		go func() {
			select {
			case m.queue <- id:
			case <-m.ctx.Done():
				m.mu.Lock()
				delete(m.queued, id)
				m.mu.Unlock()
			}
		}()
	}
	return true
}

// Retry re-queues a failed upload when its local file is still present. The
// caller is responsible for ownership/permission checks.
func (m *Manager) Retry(ctx context.Context, id int64) (*db.RecordingUpload, error) {
	if m == nil || !m.opts.Enabled || m.store == nil {
		return nil, ErrDisabled
	}
	row, err := m.store.GetRecordingUpload(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.State != db.RecordingUploadFailed {
		return row, ErrNotRetryable
	}
	if validateFilename(row.Filename) != nil {
		return row, ErrLocalMissing
	}
	// Protect before checking the file so the retention sweeper cannot remove
	// it between the existence check and the upload.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return row, ErrDisabled
	}
	_, alreadyProtected := m.protected[row.Filename]
	m.protected[row.Filename] = struct{}{}
	m.mu.Unlock()
	if !m.localFileExists(row.Filename) {
		if !alreadyProtected && !m.uploadInProgress(id) {
			m.unprotect(row.Filename)
		}
		return row, ErrLocalMissing
	}
	// The claim and everything after it run on a detached context: once the
	// failed->pending transition is committed, a client disconnect or a
	// cancelled request must not leave the row pending without a worker.
	bctx, bcancel := context.WithTimeout(context.Background(), dbTimeout)
	defer bcancel()
	claimed, err := m.store.ResetRecordingUploadForRetry(bctx, id)
	if err != nil {
		if !alreadyProtected {
			m.unprotect(row.Filename)
		}
		return nil, err
	}
	if !claimed {
		// Another request or the dispatcher moved the row out of failed;
		// leave its protection in place.
		fresh, gerr := m.store.GetRecordingUpload(ctx, id)
		if gerr != nil {
			return nil, gerr
		}
		return fresh, ErrNotRetryable
	}
	queued := m.enqueue(id)
	row.State = db.RecordingUploadPending
	row.Attempts = 0
	row.Error = ""
	row.UploadedAt = nil
	row.LocalDeleted = false
	fresh, gerr := m.store.GetRecordingUpload(bctx, id)
	if gerr != nil {
		// The row is committed and queued; report the post-claim snapshot.
		if !queued {
			return row, ErrDisabled
		}
		return row, nil
	}
	if !queued {
		return fresh, ErrDisabled
	}
	return fresh, nil
}

// uploadInProgress reports whether another worker currently owns id. It is
// only a best-effort check used to avoid dropping protection on a shared
// filename during concurrent retry requests.
func (m *Manager) uploadInProgress(id int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, queued := m.queued[id]
	return queued
}

func (m *Manager) worker() {
	defer m.wg.Done()
	for {
		if m.ctx.Err() != nil {
			return
		}
		select {
		case <-m.ctx.Done():
			return
		case id := <-m.queue:
			m.mu.Lock()
			delete(m.queued, id)
			m.active[id]++
			m.mu.Unlock()
			if m.ctx.Err() != nil {
				m.finishActive(id)
				return
			}
			m.process(id)
			m.finishActive(id)
		}
	}
}

// finishActive records that a worker finished processing id.
func (m *Manager) finishActive(id int64) {
	m.mu.Lock()
	if m.active[id] <= 1 {
		delete(m.active, id)
	} else {
		m.active[id]--
	}
	m.mu.Unlock()
}

type attemptResult int

const (
	resultSuccess attemptResult = iota
	resultFailed
	resultCanceled
)

func (m *Manager) process(id int64) {
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	row, err := m.store.GetRecordingUpload(ctx, id)
	cancel()
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return
		}
		// A transient DB error must not drop the job for the process lifetime:
		// retry later while keeping the file protected.
		m.logf("upload: load upload %d: %v; retrying later", id, err)
		m.scheduleRetry(id, 1)
		return
	}
	if row.State == db.RecordingUploadUploaded || row.State == db.RecordingUploadFailed {
		return
	}
	if err := validateFilename(row.Filename); err != nil {
		m.markFailed(row, fmt.Sprintf("invalid recording filename: %v", err))
		return
	}
	// Rows that have not been uploaded yet follow the currently configured
	// destination (so fixing RECORD_CLOUD_REMOTE redirects pending/failed
	// rows); uploaded history keeps its original remote_path snapshot.
	row.RemotePath = joinRemote(m.opts.Remote, row.Filename)
	if strings.TrimSpace(row.RemotePath) == "" || strings.HasPrefix(row.RemotePath, "-") {
		m.markFailed(row, "invalid rclone destination")
		return
	}
	localPath := filepath.Join(m.opts.Dir, row.Filename)
	if abs, aerr := filepath.Abs(localPath); aerr == nil {
		localPath = abs
	}
	st, err := os.Lstat(localPath)
	if err != nil || !st.Mode().IsRegular() {
		m.markFailed(row, "local recording file is missing")
		return
	}
	if row.SizeBytes > 0 && st.Size() != row.SizeBytes {
		m.markFailed(row, "local recording file size mismatch")
		return
	}
	row.State = db.RecordingUploadUploading
	row.Attempts++
	row.Error = ""
	row.KeepLocal = m.opts.KeepLocal
	if err := m.updateRow(row); err != nil {
		m.logf("upload: mark %s uploading: %v", row.Filename, err)
	}
	m.logf("upload: uploading %s (%d bytes) to %s (attempt %d/%d)", row.Filename, row.SizeBytes, row.RemotePath, row.Attempts, m.opts.MaxAttempts)

	args := m.rcloneArgs(localPath, row.RemotePath)
	res := m.runCopy(m.ctx, args)
	switch res.kind {
	case resultCanceled:
		// Shutdown canceled the child before it finished: keep the row pending
		// for the next start and do not count the interrupted attempt.
		row.State = db.RecordingUploadPending
		if row.Attempts > 0 {
			row.Attempts--
		}
		row.Error = ""
		if err := m.updateRow(row); err != nil {
			m.logf("upload: reset canceled upload %s: %v", row.Filename, err)
		}
		m.unprotect(row.Filename)
		return
	case resultFailed:
		row.Error = m.cleanError(res.message, rowErrorExtras(row)...)
		if res.permanent || row.Attempts >= m.opts.MaxAttempts {
			row.State = db.RecordingUploadFailed
			if err := m.updateRow(row); err != nil {
				m.logf("upload: mark %s failed: %v", row.Filename, err)
			}
			m.releaseProtection(row.ID, row.Filename)
			m.logf("upload: %s failed after %d attempt(s): %s", row.Filename, row.Attempts, row.Error)
			return
		}
		row.State = db.RecordingUploadPending
		if err := m.updateRow(row); err != nil {
			m.logf("upload: mark %s pending retry: %v", row.Filename, err)
		}
		delay := m.retryDelay(row.Attempts)
		m.logf("upload: %s attempt %d/%d failed: %s; retrying in %s", row.Filename, row.Attempts, m.opts.MaxAttempts, row.Error, delay)
		m.scheduleRetry(row.ID, row.Attempts)
		return
	}

	uploadedAt := m.opts.Now().UTC()
	row.State = db.RecordingUploadUploaded
	row.UploadedAt = &uploadedAt
	row.Error = ""
	// Persist the uploaded state before deleting the local file: if the DB
	// write fails or the process dies in between, the local copy remains and
	// the row still needs cleanup rather than losing the file.
	if err := m.updateRow(row); err != nil {
		// Keep the local file protected and retry the whole (idempotent) upload
		// later: dropping protection here could let the sweeper delete the only
		// local copy while the row stays "uploading".
		m.logf("upload: persist uploaded state for %s: %v; keeping file protected and retrying", row.Filename, err)
		m.scheduleRetry(row.ID, 1)
		return
	}
	if !m.opts.KeepLocal {
		if rerr := os.Remove(localPath); rerr == nil {
			row.LocalDeleted = true
			if cb := m.opts.OnLocalRemoved; cb != nil {
				cb(row.Filename, row.SizeBytes)
			}
		} else if errors.Is(rerr, os.ErrNotExist) {
			row.LocalDeleted = true
			if cb := m.opts.OnLocalRemoved; cb != nil {
				cb(row.Filename, row.SizeBytes)
			}
		} else {
			row.Error = m.cleanError("uploaded, but deleting local file failed: "+rerr.Error(), rowErrorExtras(row)...)
			m.logf("upload: %s uploaded but local delete failed: %v", row.Filename, rerr)
		}
		if err := m.updateRow(row); err != nil {
			m.logf("upload: persist local delete state for %s: %v", row.Filename, err)
		}
	}
	m.releaseProtection(row.ID, row.Filename)
	m.logf("upload: uploaded %s to %s (local_deleted=%v)", row.Filename, row.RemotePath, row.LocalDeleted)
}

type copyResult struct {
	kind      attemptResult
	message   string
	permanent bool
}

// runCopy executes one rclone copyto attempt, translating cancellation and
// non-zero exit codes into a copyResult.
func (m *Manager) runCopy(ctx context.Context, args []string) copyResult {
	run := m.opts.Run
	var (
		code int
		out  string
		err  error
	)
	if run != nil {
		code, out, err = run(ctx, args)
	} else {
		code, out, err = runRclone(ctx, m.opts.RcloneBin, args)
	}
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return copyResult{kind: resultCanceled}
		}
		return copyResult{kind: resultFailed, message: strings.TrimSpace(err.Error())}
	}
	if ctx.Err() != nil {
		return copyResult{kind: resultCanceled}
	}
	if code != 0 {
		msg := fmt.Sprintf("rclone exited with code %d", code)
		if tail := strings.TrimSpace(out); tail != "" {
			msg += ": " + tail
		}
		return copyResult{kind: resultFailed, message: msg, permanent: permanentExitCodes[code]}
	}
	return copyResult{kind: resultSuccess}
}

// rcloneArgs builds the rclone copyto invocation. Flags precede the "--"
// terminator and the two paths follow it, which is the only form rclone's
// pflag parser accepts (a "--" before the flags turns every flag into a
// positional argument).
func (m *Manager) rcloneArgs(localPath, remotePath string) []string {
	args := []string{
		"copyto",
		"--retries=3",
		"--low-level-retries=10",
		"--retries-sleep=5s",
		"--contimeout=30s",
		"--timeout=5m",
		"--stats=0",
		"--log-level=ERROR",
		"--no-traverse",
	}
	if m.opts.RcloneConfig != "" {
		args = append(args, "--config="+m.opts.RcloneConfig)
	}
	if m.opts.BWLimit != "" {
		args = append(args, "--bwlimit="+m.opts.BWLimit)
	}
	args = append(args, "--", localPath, remotePath)
	return args
}

func (m *Manager) retryDelay(attempts int) time.Duration {
	delay := m.opts.RetryBase
	for i := 1; i < attempts; i++ {
		if delay >= maxRetryDelay/2 {
			return maxRetryDelay
		}
		delay *= 2
	}
	if delay > maxRetryDelay {
		return maxRetryDelay
	}
	return delay
}

func (m *Manager) scheduleRetry(id int64, attempts int) {
	delay := m.retryDelay(attempts)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		m.mu.Lock()
		delete(m.timers, timer)
		closed := m.closed
		m.mu.Unlock()
		if !closed {
			m.enqueue(id)
		}
	})
	m.timers[timer] = struct{}{}
	m.mu.Unlock()
}

// Close cancels pending retry timers and in-flight rclone processes, lets the
// dispatcher persist already handed-off finalizations, and waits briefly for
// workers to store their state. Interrupted uploads stay pending and resume on
// the next start.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.closed = true
		for t := range m.timers {
			t.Stop()
		}
		m.timers = make(map[*time.Timer]struct{})
		m.mu.Unlock()
		if m.cancel != nil {
			m.cancel()
		}
		if m.queue != nil {
			done := make(chan struct{})
			go func() {
				m.wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(closeWait):
				m.logf("upload: timed out waiting for workers to stop")
			}
		}
	})
}

// runRclone runs the rclone binary with a filtered environment and bounded
// combined output capture.
func runRclone(ctx context.Context, bin string, args []string) (int, string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = rcloneEnv()
	configureCommand(cmd)
	var out tailBuffer
	out.limit = 4096
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err == nil {
		return 0, out.String(), nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), out.String(), nil
	}
	return -1, out.String(), err
}

// rcloneEnv returns the environment passed to the rclone child: the variables
// rclone and its backends need (including deliberate RCLONE_* configuration
// such as RCLONE_CONFIG or RCLONE_CONFIG_<REMOTE>_*), but never rtmp-relay's
// own secrets from the systemd EnvironmentFile (JWT_SECRET, ADMIN_PASSWORD,
// RECORD_*).
func rcloneEnv() []string {
	allowed := map[string]bool{
		"PATH": true, "HOME": true, "USER": true, "LOGNAME": true,
		"TMPDIR": true, "TEMP": true, "TMP": true,
		"LANG": true, "LC_ALL": true, "LC_CTYPE": true, "TZ": true,
		"XDG_CONFIG_HOME": true, "XDG_CACHE_HOME": true, "XDG_CONFIG_DIRS": true,
		"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true,
		"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "REQUESTS_CA_BUNDLE": true, "CURL_CA_BUNDLE": true,
		// Windows process basics (local dev/tests).
		"SYSTEMROOT": true, "SYSTEMDRIVE": true, "WINDIR": true, "APPDATA": true, "LOCALAPPDATA": true,
		"USERPROFILE": true, "COMSPEC": true, "PATHEXT": true, "OS": true,
		"NUMBER_OF_PROCESSORS": true, "PROCESSOR_ARCHITECTURE": true,
	}
	out := make([]string, 0, 24)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "RCLONE_") || allowed[upper] {
			out = append(out, kv)
		}
	}
	return out
}

// tailBuffer keeps the last limit bytes written to it; safe for concurrent
// writes because os/exec copies stdout and stderr from separate goroutines.
type tailBuffer struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.limit {
		b.buf = b.buf[len(b.buf)-b.limit:]
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// cleanError strips control sequences and secrets/paths that may appear in
// rclone failure output before it is stored in the DB, logged or returned by
// the API: configured remote base and remote name, destination base of the
// row being uploaded, rclone binary/config paths, recording directory,
// credential-looking values (key=value, JSON pairs, Authorization headers) and
// URL userinfo. extras are additional literal strings to redact.
func (m *Manager) cleanError(s string, extras ...string) string {
	s = ansiRe.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	repl := []string{
		m.opts.RcloneConfig, "[config]",
		m.opts.Remote, "[remote]",
		strings.TrimRight(m.opts.Remote, "/"), "[remote]",
		m.opts.Dir, "[recordings]",
		m.opts.RcloneBin, "[rclone]",
	}
	if envCfg := strings.TrimSpace(os.Getenv("RCLONE_CONFIG")); envCfg != "" {
		repl = append(repl, envCfg, "[config]")
	}
	if name := remoteName(m.opts.Remote); name != "" {
		repl = append(repl, name, "[remote]")
	}
	for _, e := range extras {
		repl = append(repl, e, "[remote]")
	}
	// Apply the longest values first so a sub-path does not shadow its parent.
	type pair struct{ from, to string }
	pairs := make([]pair, 0, len(repl)/2)
	for i := 0; i+1 < len(repl); i += 2 {
		if len(strings.TrimSpace(repl[i])) >= 3 {
			pairs = append(pairs, pair{repl[i], repl[i+1]})
		}
	}
	for i := 0; i < len(pairs); i++ {
		for j := i + 1; j < len(pairs); j++ {
			if len(pairs[j].from) > len(pairs[i].from) {
				pairs[i], pairs[j] = pairs[j], pairs[i]
			}
		}
	}
	for _, p := range pairs {
		s = strings.ReplaceAll(s, p.from, p.to)
	}
	s = credentialRe.ReplaceAllString(s, "$1=[redacted]")
	s = jsonCredentialRe.ReplaceAllString(s, `"$1":"[redacted]"`)
	s = bearerRe.ReplaceAllString(s, "$1 [redacted]")
	s = urlUserRe.ReplaceAllString(s, "$1[redacted]@")
	return truncateError(s)
}

// remoteName returns the rclone remote name in a destination spec such as
// "gdrive:recordings" (empty for local paths and Windows drive paths).
func remoteName(remote string) string {
	colon := strings.IndexByte(remote, ':')
	if colon < 3 {
		return ""
	}
	isDrive := colon == 1 && len(remote) > 2 && (remote[2] == '/' || remote[2] == '\\') && isASCIILetter(remote[0])
	if isDrive {
		return ""
	}
	return remote[:colon]
}

// rowErrorExtras lists destination strings of row that must be redacted from
// sanitized errors (the base stored on the row and its remote name), so rows
// created before a RECORD_CLOUD_REMOTE change do not leak the old path.
func rowErrorExtras(row *db.RecordingUpload) []string {
	if row == nil || row.Filename == "" {
		return nil
	}
	base := strings.TrimRight(strings.TrimSuffix(row.RemotePath, row.Filename), "/")
	if len(base) < 3 {
		return nil
	}
	out := []string{base}
	if name := remoteName(base); name != "" && name != base {
		out = append(out, name)
	} else if !strings.HasSuffix(base, ":") {
		out = append(out, base+":")
	}
	return out
}

// ValidateRemote checks a cloud destination base (see recsettings.ValidateRemote).
func ValidateRemote(remote string) error { return recsettings.ValidateRemote(remote) }

// ValidateOptions validates the rclone-related options used when cloud
// uploading is enabled. The receiver has already trimmed the fields and
// applied defaults.
func ValidateOptions(opts Options) error {
	if err := ValidateRemote(opts.Remote); err != nil {
		return err
	}
	if err := validateOptionText("RECORD_CLOUD_RCLONE_CONFIG", opts.RcloneConfig, 1024); err != nil {
		return err
	}
	if err := validateOptionText("RECORD_CLOUD_BWLIMIT", opts.BWLimit, 256); err != nil {
		return err
	}
	if err := validateOptionText("RECORD_CLOUD_RCLONE_BIN", opts.RcloneBin, 1024); err != nil {
		return err
	}
	return nil
}

// SanitizeMessage strips control sequences and redacts remote/config/binary/
// directory paths and credential-looking values from an rclone message. It is
// used for messages produced outside a Manager (connection test, version).
func SanitizeMessage(msg, remote, configPath, bin, dir string, extras ...string) string {
	m := &Manager{opts: Options{Remote: remote, RcloneConfig: configPath, RcloneBin: bin, Dir: dir}}
	return m.cleanError(msg, extras...)
}

func validateOptionText(name, value string, maxLen int) error {
	if len(value) > maxLen {
		return fmt.Errorf("%s is too long", name)
	}
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s must not start with '-'", name)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return fmt.Errorf("%s contains control characters", name)
		}
	}
	return nil
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// validateFilename accepts only a plain .flv base name (never a path) so a
// row cannot point the uploader or local delete at another file.
func validateFilename(name string) error {
	if name == "" {
		return errors.New("empty filename")
	}
	if name == "." || name == ".." || strings.HasPrefix(name, "-") {
		return errors.New("invalid filename")
	}
	if filepath.Base(name) != name || strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return errors.New("filename must be a base name")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return errors.New("filename contains control characters")
		}
	}
	if !strings.HasSuffix(strings.ToLower(name), ".flv") {
		return errors.New("filename must end in .flv")
	}
	return nil
}

// joinRemote joins an rclone destination base and a filename. "remote:" keeps
// the colon form without a leading slash; other bases get a single slash.
func joinRemote(base, filename string) string {
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, ":") {
		return base + filename
	}
	return base + "/" + filename
}

func truncateError(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// Collapse whitespace/newlines so the error fits one DB column and one UI
	// line while preserving the rclone message tail.
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > maxErrorRunes {
		s = string(runes[len(runes)-maxErrorRunes:])
	}
	return s
}

// Version runs "<bin> version" with a short timeout and returns the first
// line (for example "rclone v1.76.0").
func Version(ctx context.Context, bin string) (string, error) {
	if strings.TrimSpace(bin) == "" {
		bin = defaultRcloneBin
	}
	code, out, err := runRclone(ctx, bin, []string{"version"})
	if err != nil {
		return "", err
	}
	if code != 0 {
		msg := fmt.Sprintf("rclone exited with code %d", code)
		if tail := strings.TrimSpace(out); tail != "" {
			msg += ": " + tail
		}
		return "", errors.New(msg)
	}
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line, nil
		}
	}
	return "", errors.New("rclone version output was empty")
}

// CheckDestination verifies that the rclone destination is usable by running
// "rclone mkdir" on the configured remote base (creating the destination
// directory if needed). Errors are sanitized before being returned.
func CheckDestination(ctx context.Context, remote, bin, configPath, bwlimit string) (string, error) {
	remote = strings.TrimSpace(remote)
	bin = strings.TrimSpace(bin)
	if bin == "" {
		bin = defaultRcloneBin
	}
	configPath = strings.TrimSpace(configPath)
	bwlimit = strings.TrimSpace(bwlimit)
	if err := ValidateRemote(remote); err != nil {
		return "", err
	}
	args := []string{
		"mkdir",
		"--retries=1",
		"--contimeout=15s",
		"--timeout=30s",
		"--stats=0",
		"--log-level=ERROR",
	}
	if configPath != "" {
		args = append(args, "--config="+configPath)
	}
	if bwlimit != "" {
		args = append(args, "--bwlimit="+bwlimit)
	}
	args = append(args, "--", remote)
	code, out, err := runRclone(ctx, bin, args)
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.New("connection test timed out")
		}
		return "", errors.New(SanitizeMessage(err.Error(), remote, configPath, bin, "", bwlimit))
	}
	if ctx.Err() != nil {
		return "", errors.New("connection test timed out")
	}
	if code != 0 {
		msg := fmt.Sprintf("rclone exited with code %d", code)
		if tail := strings.TrimSpace(out); tail != "" {
			msg += ": " + tail
		}
		return "", errors.New(SanitizeMessage(msg, remote, configPath, bin, "", bwlimit))
	}
	return "destination is reachable", nil
}
