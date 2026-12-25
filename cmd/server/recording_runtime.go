package main

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"rtmp-relay/internal/db"
	"rtmp-relay/internal/record"
	"rtmp-relay/internal/recordupload"
	"rtmp-relay/internal/recsettings"
)

// recordingRuntime owns the live recorder/upload managers and applies WebUI
// recording settings changes at runtime without restarting the server.
//
// The recorder manager is stable (its mutable settings are updated atomically
// via record.Manager.ApplySettings). The upload manager is replaced as a whole
// on cloud-related changes: the old manager is closed (cancel in-flight rclone
// and persist state) and a fresh manager performs startup recovery/protection
// with the new options. While a swap is in progress, finalized recording
// events from the recorder are deferred and handed to the new manager
// afterwards, and the retention sweeper conservatively treats every file as
// protected.
type recordingRuntime struct {
	db       *db.DB
	dir      string
	defaults recsettings.Defaults
	// recorder is published atomically because upload workers started by
	// start() can finish and delete files before main assigns the recorder.
	recorder atomic.Pointer[record.Manager]
	logf     func(format string, args ...any)

	applyMu sync.Mutex

	mu       sync.Mutex
	cur      atomic.Pointer[recordupload.Manager]
	swapping bool
	closed   bool
	deferred []record.Finalized
	lastOpts recordupload.Options
	hasLast  bool
}

func newRecordingRuntime(database *db.DB, dir string, defaults recsettings.Defaults, logf func(string, ...any)) *recordingRuntime {
	return &recordingRuntime{db: database, dir: dir, defaults: defaults, logf: logf}
}

// Defaults implements api.RecordingRuntime.
func (r *recordingRuntime) Defaults() recsettings.Defaults { return r.defaults }

// setRecorder publishes the recorder manager constructed by main.
func (r *recordingRuntime) setRecorder(m *record.Manager) { r.recorder.Store(m) }

func (r *recordingRuntime) recorderManager() *record.Manager { return r.recorder.Load() }

// CurrentUploads implements api.RecordingRuntime.
func (r *recordingRuntime) CurrentUploads() *recordupload.Manager {
	if r == nil {
		return nil
	}
	return r.cur.Load()
}

func (r *recordingRuntime) uploadOptions(s recsettings.Settings) recordupload.Options {
	return recordupload.Options{
		Enabled:      s.CloudEnabled && s.Enabled,
		Dir:          r.dir,
		Remote:       s.CloudRemote,
		RcloneBin:    s.RcloneBin,
		RcloneConfig: s.RcloneConfig,
		KeepLocal:    s.KeepLocal,
		Concurrency:  s.Concurrency,
		MaxAttempts:  s.MaxAttempts,
		BWLimit:      s.BWLimit,
		Logf:         r.logf,
		OnLocalRemoved: func(_ string, size int64) {
			if rec := r.recorderManager(); rec != nil {
				rec.ForgetLocalFile(size)
			}
		},
		IsActive: func(name string) bool {
			if rec := r.recorderManager(); rec != nil {
				return rec.IsRecordingFile(name)
			}
			return false
		},
	}
}

func timeDurationDays(days int) time.Duration {
	return time.Duration(days) * 24 * time.Hour
}

func timeDurationMinutes(minutes int) time.Duration {
	return time.Duration(minutes) * time.Minute
}

func uploadOptionsEqual(a, b recordupload.Options) bool {
	return a.Enabled == b.Enabled &&
		a.Dir == b.Dir &&
		a.Remote == b.Remote &&
		a.RcloneBin == b.RcloneBin &&
		a.RcloneConfig == b.RcloneConfig &&
		a.KeepLocal == b.KeepLocal &&
		a.Concurrency == b.Concurrency &&
		a.MaxAttempts == b.MaxAttempts &&
		a.BWLimit == b.BWLimit
}

// Closed reports whether Close has started.
func (r *recordingRuntime) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// start builds the initial upload manager for the effective settings. It must
// run before the recorder manager is constructed so recovery protects pending
// upload files from the recorder's initial retention sweep. r.recorder is
// assigned right after construction; uploads finishing in the short window
// before that skip the byte-release callback because the recorder has not
// counted any files yet.
func (r *recordingRuntime) start(s recsettings.Settings) {
	opts := r.uploadOptions(s)
	m, err := recordupload.NewManager(r.db, opts)
	if err != nil {
		r.logf("WARNING: cloud recording disabled: %v", err)
		opts.Enabled = false
		m, _ = recordupload.NewManager(r.db, opts)
	}
	r.mu.Lock()
	r.cur.Store(m)
	r.lastOpts = opts
	r.hasLast = true
	r.mu.Unlock()
}

// enqueue hands a finalized recording to the current upload manager; events
// arriving during a manager swap are deferred until the new manager is live.
func (r *recordingRuntime) enqueue(ev record.Finalized) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.swapping {
		r.deferred = append(r.deferred, ev)
		return
	}
	if m := r.cur.Load(); m != nil {
		m.Enqueue(ev)
	}
}

// isProtected is consulted by the recorder's retention sweeper. During a
// manager swap every file is reported protected.
func (r *recordingRuntime) isProtected(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.swapping {
		return true
	}
	m := r.cur.Load()
	return m != nil && m.IsProtected(name)
}

// Apply implements api.RecordingRuntime: it updates the live recorder
// settings and, when cloud upload options changed, replaces the upload
// manager. The caller validates s first.
func (r *recordingRuntime) Apply(s recsettings.Settings) error {
	if err := recsettings.Validate(s); err != nil {
		return err
	}
	r.applyMu.Lock()
	defer r.applyMu.Unlock()
	if r.isClosed() {
		return errors.New("recording runtime is shutting down")
	}

	if rec := r.recorderManager(); rec != nil {
		rec.ApplySettings(record.LiveSettings{
			Enabled:         s.Enabled,
			MaxFileBytes:    int64(s.MaxSizeMB) << 20,
			MaxTotalBytes:   int64(s.MaxTotalGB) << 30,
			Retention:       timeDurationDays(s.RetentionDays),
			SegmentDuration: timeDurationMinutes(s.SegmentMinutes),
			SegmentBytes:    int64(s.SegmentSizeMB) << 20,
		})
	}
	opts := r.uploadOptions(s)
	if opts.Enabled {
		if err := recordupload.ValidateOptions(opts); err != nil {
			return err
		}
	}
	r.mu.Lock()
	if r.hasLast && uploadOptionsEqual(r.lastOpts, opts) {
		r.mu.Unlock()
		r.logf("recording settings applied: enabled=%v cloud=%v max_file=%dMiB max_total=%dGiB retention=%dd segment=%dm/%dMiB", s.Enabled, opts.Enabled, s.MaxSizeMB, s.MaxTotalGB, s.RetentionDays, s.SegmentMinutes, s.SegmentSizeMB)
		return nil
	}
	r.swapping = true
	old := r.cur.Load()
	prevOpts := r.lastOpts
	r.mu.Unlock()

	if old != nil {
		old.Close()
	}
	nw, err := recordupload.NewManager(r.db, opts)
	if err != nil {
		// The options were validated above, so this is unexpected; restore the
		// previous configuration so cloud uploads keep working.
		r.logf("upload: apply new cloud settings failed (%v); restoring previous configuration", err)
		restore := prevOpts
		if !r.hasLast {
			restore = opts
			restore.Enabled = false
		}
		nw, _ = recordupload.NewManager(r.db, restore)

		r.mu.Lock()
		r.cur.Store(nw)
		deferred := r.deferred
		r.deferred = nil
		r.swapping = false
		r.mu.Unlock()
		for _, ev := range deferred {
			nw.Enqueue(ev)
		}
		return err
	}

	r.mu.Lock()
	r.cur.Store(nw)
	r.lastOpts = opts
	r.hasLast = true
	deferred := r.deferred
	r.deferred = nil
	r.swapping = false
	r.mu.Unlock()
	for _, ev := range deferred {
		nw.Enqueue(ev)
	}
	r.logf("recording settings applied: enabled=%v cloud=%v max_file=%dMiB max_total=%dGiB retention=%dd segment=%dm/%dMiB", s.Enabled, opts.Enabled, s.MaxSizeMB, s.MaxTotalGB, s.RetentionDays, s.SegmentMinutes, s.SegmentSizeMB)
	return nil
}

// Close stops the current upload manager (used during server shutdown after
// the recorder has been closed).
func (r *recordingRuntime) Close() {
	if r == nil {
		return
	}
	r.applyMu.Lock()
	defer r.applyMu.Unlock()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.swapping = true
	old := r.cur.Load()
	r.mu.Unlock()
	if old != nil {
		old.Close()
	}
}
