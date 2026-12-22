package api

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
)

// errorRewritingWriter intercepts the plain-text 404/405 responses produced by
// a bare http.ServeMux so serveAPI can rewrite them as the documented JSON
// error shape. Handlers that write their own JSON errors (Content-Type already
// set to application/json) pass through untouched.
type errorRewritingWriter struct {
	http.ResponseWriter
	intercept bool
	status    int
	wrote     bool
}

func (w *errorRewritingWriter) WriteHeader(code int) {
	if !w.wrote && (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) &&
		strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		w.wrote = true
		w.intercept = true
		w.status = code
		return
	}
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *errorRewritingWriter) Write(p []byte) (int, error) {
	if w.intercept {
		return len(p), nil
	}
	w.wrote = true
	return w.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *errorRewritingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *errorRewritingWriter) Flush() {
	if !w.intercept {
		if f, ok := w.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
	}
}

// Hijack keeps WebSocket upgrades working through the wrapper.
func (w *errorRewritingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("api: response writer does not support hijacking")
	}
	return h.Hijack()
}

// serveAPI dispatches to the API mux and rewrites the mux's default plain-text
// 404/405 responses into {"error": "..."} JSON.
func serveAPI(mux *http.ServeMux, w http.ResponseWriter, r *http.Request) {
	ew := &errorRewritingWriter{ResponseWriter: w}
	mux.ServeHTTP(ew, r)
	if !ew.intercept {
		return
	}
	msg := "not found"
	if ew.status == http.StatusMethodNotAllowed {
		msg = "method not allowed"
	}
	ew.Header().Del("Content-Length")
	ew.Header().Set("Content-Type", "application/json; charset=utf-8")
	ew.ResponseWriter.WriteHeader(ew.status)
	_ = json.NewEncoder(ew.ResponseWriter).Encode(map[string]string{"error": msg})
}
