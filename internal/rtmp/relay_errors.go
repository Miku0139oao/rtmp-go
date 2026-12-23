package rtmp

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Relay error classes surfaced through RelayRuntime.ErrorClass and the API/UI.
const (
	// RelayErrorClassRetryable marks transient failures (dial/TCP/TLS errors,
	// timeouts, DNS errors, EOF, dropped connections) that are retried with
	// exponential backoff.
	RelayErrorClassRetryable = "retryable"
	// RelayErrorClassPermanent marks failures that retrying cannot fix (invalid
	// target URL, an address refused by the SSRF guard, or an explicit platform
	// rejection during the connect/publish handshake).
	RelayErrorClassPermanent = "permanent"
)

// PublishRejectedError is returned when the target platform explicitly refuses
// the handshake: a connect/createStream/publish `_error` response or an
// `onStatus` error such as NetConnection.Connect.Rejected or
// NetStream.Publish.BadName. It is a permanent relay error.
type PublishRejectedError struct {
	// Stage is "connect", "createStream" or "publish".
	Stage       string
	Code        string
	Description string
}

func (e *PublishRejectedError) Error() string {
	detail := e.Code
	if e.Description != "" {
		if detail != "" {
			detail += " (" + e.Description + ")"
		} else {
			detail = e.Description
		}
	}
	if detail == "" {
		detail = "rejected by server"
	}
	stage := e.Stage
	if stage == "" {
		stage = "publish"
	}
	return fmt.Sprintf("rtmp: %s rejected: %s", stage, detail)
}

// BlockedAddressError is returned when the SSRF guard refuses to dial a target
// because it is (or resolves to) a loopback, private or link-local address. It
// is a permanent relay error.
type BlockedAddressError struct {
	Reason string
}

func (e *BlockedAddressError) Error() string { return e.Reason }

// InvalidTargetError wraps a target URL that cannot be parsed or published to
// (for example an unsupported scheme). It is a permanent relay error.
type InvalidTargetError struct {
	Err error
}

func (e *InvalidTargetError) Error() string { return "rtmp: " + e.Err.Error() }
func (e *InvalidTargetError) Unwrap() error { return e.Err }

// IsPermanentRelayError reports whether err is a failure that retrying cannot
// fix: invalid target URL, an SSRF-blocked address, or an explicit platform
// rejection during the handshake.
func IsPermanentRelayError(err error) bool {
	if err == nil {
		return false
	}
	var rej *PublishRejectedError
	var blocked *BlockedAddressError
	var invalid *InvalidTargetError
	var perm *permanentRelayError
	return errors.As(err, &rej) || errors.As(err, &blocked) ||
		errors.As(err, &invalid) || errors.As(err, &perm)
}

// RelayErrorClass classifies err as RelayErrorClassPermanent or
// RelayErrorClassRetryable. It returns "" for a nil error.
func RelayErrorClass(err error) string {
	if err == nil {
		return ""
	}
	if IsPermanentRelayError(err) {
		return RelayErrorClassPermanent
	}
	return RelayErrorClassRetryable
}

var urlInTextRe = regexp.MustCompile(`(?i)\b(?:rtmps?|https?)://[^\s"'<>]+`)

// SanitizeErrorText returns a display- and alert-safe form of msg that never
// contains secrets or a full URL (target and webhook URLs commonly embed
// credentials or stream keys). Every occurrence of a non-empty secret is
// replaced, and any URL is reduced to scheme://host/••••••••.
func SanitizeErrorText(msg string, secrets ...string) string {
	for _, s := range secrets {
		if s == "" {
			continue
		}
		msg = strings.ReplaceAll(msg, s, "••••••••")
		if esc := url.PathEscape(s); esc != s && esc != "" {
			msg = strings.ReplaceAll(msg, esc, "••••••••")
		}
	}
	return urlInTextRe.ReplaceAllStringFunc(msg, func(raw string) string {
		trimmed := strings.TrimRight(raw, ".,;:)]}")
		suffix := raw[len(trimmed):]
		u, err := url.Parse(trimmed)
		if err != nil || u.Host == "" {
			return "••••••••" + suffix
		}
		return u.Scheme + "://" + u.Host + "/••••••••" + suffix
	})
}
