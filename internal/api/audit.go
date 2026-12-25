package api

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
)

const (
	auditMaxDetailBytes = 4096
	auditMaxTextRunes   = 240
)

type auditCaptureKey struct{}

type auditCapture struct {
	action       string
	targetType   string
	targetID     string
	targetName   string
	detail       map[string]any
	skip         bool
	forceFailure bool
}

func auditFrom(r *http.Request) *auditCapture {
	c, _ := r.Context().Value(auditCaptureKey{}).(*auditCapture)
	return c
}

// auditSetAction overrides the audit action name for the current request.
func auditSetAction(r *http.Request, action string) {
	if c := auditFrom(r); c != nil {
		c.action = action
	}
}

// auditSetTarget sets the non-sensitive target identifier/name.
func auditSetTarget(r *http.Request, id int64, name string) {
	if c := auditFrom(r); c != nil {
		c.targetID = strconv.FormatInt(id, 10)
		c.targetName = name
	}
}

// auditSetTargetRef sets a string target reference.
func auditSetTargetRef(r *http.Request, id, name string) {
	if c := auditFrom(r); c != nil {
		c.targetID = id
		c.targetName = name
	}
}

// auditSetDetail merges sanitized metadata into the audit entry.
func auditSetDetail(r *http.Request, detail map[string]any) {
	c := auditFrom(r)
	if c == nil {
		return
	}
	if c.detail == nil {
		c.detail = make(map[string]any, len(detail))
	}
	for k, v := range detail {
		c.detail[k] = v
	}
}

// auditSetFailure marks the audit outcome as failure even when the handler
// answers with a 2xx status (for example a connectivity test reporting ok:false).
func auditSetFailure(r *http.Request) {
	if c := auditFrom(r); c != nil {
		c.forceFailure = true
	}
}

// auditSkip suppresses the audit entry for this request (used by dry-run).
func auditSkip(r *http.Request) {
	if c := auditFrom(r); c != nil {
		c.skip = true
	}
}

func auditTargetType(action string) string {
	if i := strings.IndexByte(action, '.'); i > 0 {
		return action[:i]
	}
	return action
}

type auditStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *auditStatusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *auditStatusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *auditStatusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// audited wraps a mutating handler so the outcome is recorded in the audit log
// regardless of which early-return path the handler takes. Handlers enrich the
// entry via auditSetAction/auditSetTarget/auditSetDetail.
func (rt *Router) audited(action string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rt.db == nil {
			next(w, r)
			return
		}
		cap := &auditCapture{action: action, targetType: auditTargetType(action)}
		// Nested relay routes carry the stream key id in "id" and the relay id
		// in "relayID"; only prefill when the single "id" names the target row
		// itself. Success paths call auditSetTarget with the real target id.
		if r.PathValue("relayID") == "" {
			if id := r.PathValue("id"); id != "" {
				// Only numeric row ids are recorded; never persist arbitrary path
				// text (a client could put a stream key or secret in the id slot).
				if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 && strconv.FormatInt(n, 10) == id {
					cap.targetID = id
				}
			}
		}
		ctx := context.WithValue(r.Context(), auditCaptureKey{}, cap)
		sw := &auditStatusWriter{ResponseWriter: w}
		next(sw, r.WithContext(ctx))
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		if cap.skip {
			return
		}
		result := db.AuditResultSuccess
		if status >= 400 || cap.forceFailure {
			result = db.AuditResultFailure
		}
		rt.recordAudit(r, cap.action, auditTargetType(cap.action), cap.targetID, cap.targetName, cap.detail, result, status)
	}
}

// recordAudit persists one sanitized audit entry. Audit failures are logged and
// never fail the user request or handler.
func (rt *Router) recordAudit(r *http.Request, action, targetType, targetID, targetName string, detail map[string]any, result string, status int) {
	if rt.db == nil {
		return
	}
	entry := &db.AuditLog{
		Action:     sanitizeAuditText(action, 80),
		TargetType: sanitizeAuditText(targetType, 40),
		TargetID:   sanitizeAuditText(targetID, 64),
		TargetName: sanitizeAuditText(targetName, 160),
		IP:         sanitizeAuditText(clientIP(r), 64),
		Result:     result,
		StatusCode: status,
		Detail:     sanitizeAuditDetail(detail),
	}
	if actor := auth.UserFromContext(r.Context()); actor != nil {
		entry.ActorID = actor.ID
		entry.ActorUsername = sanitizeAuditText(actor.Username, 80)
		entry.ActorRole = sanitizeAuditText(actor.Role, 20)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	if err := rt.db.InsertAuditLog(ctx, entry); err != nil {
		log.Printf("api: insert audit log: %v", err)
		return
	}
	if rt.opts.AuditRetentionDays > 0 || rt.opts.AuditMaxEntries > 0 {
		if _, err := rt.db.PruneAuditLogs(ctx, rt.opts.AuditRetentionDays, rt.opts.AuditMaxEntries); err != nil {
			log.Printf("api: prune audit log: %v", err)
		}
	}
}

var auditBlockedKeyParts = []string{
	"password", "passwd", "secret", "token", "stream_key", "streamkey",
	"jwt", "cookie", "authorization", "credential", "hash", "private_key",
	"url", "apikey", "api_key",
}

func auditKeyAllowed(key string) bool {
	lower := strings.ToLower(key)
	for _, bad := range auditBlockedKeyParts {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	return true
}

// sanitizeAuditDetail filters and bounds metadata before it reaches SQLite so
// no secret can be persisted even if a caller passes it accidentally.
func sanitizeAuditDetail(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := sanitizeAuditMap(in, 0)
	if len(out) == 0 {
		return nil
	}
	b, err := json.Marshal(out)
	if err != nil || len(b) > auditMaxDetailBytes {
		return map[string]any{"truncated": true}
	}
	return out
}

func sanitizeAuditMap(in map[string]any, depth int) map[string]any {
	if depth > 2 {
		return map[string]any{"truncated": true}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if !auditKeyAllowed(k) {
			continue
		}
		if sv, ok := sanitizeAuditValue(v, depth); ok {
			out[sanitizeAuditText(k, 64)] = sv
		}
	}
	return out
}

func sanitizeAuditValue(v any, depth int) (any, bool) {
	switch x := v.(type) {
	case nil:
		return nil, true
	case string:
		return sanitizeAuditText(x, auditMaxTextRunes), true
	case bool:
		return x, true
	case int:
		return x, true
	case int64:
		return x, true
	case float64:
		return x, true
	case []string:
		if len(x) > 32 {
			x = x[:32]
		}
		out := make([]string, len(x))
		for i, s := range x {
			out[i] = sanitizeAuditText(s, auditMaxTextRunes)
		}
		return out, true
	case []any:
		if len(x) > 32 {
			x = x[:32]
		}
		out := make([]any, 0, len(x))
		for _, item := range x {
			if sv, ok := sanitizeAuditValue(item, depth+1); ok {
				out = append(out, sv)
			}
		}
		return out, true
	case map[string]any:
		return sanitizeAuditMap(x, depth+1), true
	default:
		return nil, false
	}
}

// sanitizeAuditText strips control characters, trims, and bounds a text field.
func sanitizeAuditText(s string, maxRunes int) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		if n >= maxRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func (rt *Router) handleListAuditLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > 200 {
			writeErr(w, http.StatusBadRequest, "limit must be between 1 and 200")
			return
		}
		limit = n
	}
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, "offset must be a non-negative integer")
			return
		}
		offset = n
	}
	result := strings.TrimSpace(q.Get("result"))
	if result != "" && result != db.AuditResultSuccess && result != db.AuditResultFailure {
		writeErr(w, http.StatusBadRequest, "result must be success or failure")
		return
	}
	entries, total, err := rt.db.ListAuditLogs(r.Context(), db.AuditQuery{
		Action:     q.Get("action"),
		Actor:      q.Get("actor"),
		Result:     result,
		TargetType: q.Get("target_type"),
		Search:     q.Get("q"),
		Limit:      limit,
		Offset:     offset,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to list audit logs")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": entries,
		"total":   total,
		"limit":   limit,
		"offset":  offset,
	})
}
