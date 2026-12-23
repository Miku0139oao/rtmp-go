package rtmp

import (
	"errors"
	"fmt"
	"net"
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
// credentials or stream keys). Any URL is first reduced to
// scheme://host/•••••••• (userinfo is dropped), then every occurrence of a
// non-empty secret is replaced. Masking URLs first means a secret that happens
// to be a scheme fragment (for example "https") cannot disable URL masking and
// leave a URL token exposed.
func SanitizeErrorText(msg string, secrets ...string) string {
	msg = urlInTextRe.ReplaceAllStringFunc(msg, func(raw string) string {
		trimmed := strings.TrimRight(raw, ".,;:)]}")
		suffix := raw[len(trimmed):]
		u, err := url.Parse(trimmed)
		if err != nil || u.Host == "" {
			return "••••••••" + suffix
		}
		host := u.Hostname()
		if host == "" {
			return "••••••••" + suffix
		}
		if port := u.Port(); port != "" {
			host = net.JoinHostPort(host, port)
		}
		return u.Scheme + "://" + host + "/••••••••" + suffix
	})
	for _, s := range secrets {
		if s == "" {
			continue
		}
		msg = strings.ReplaceAll(msg, s, "••••••••")
		if esc := url.PathEscape(s); esc != s && esc != "" {
			msg = strings.ReplaceAll(msg, esc, "••••••••")
		}
	}
	return msg
}

// relayErrorSecrets returns the stored stream secret together with the
// normalized forms BuildPublishURL/parsePublishURL actually send to the
// platform (query-style secrets, leading-slash trimmed names, base URL query
// tokens). Platforms often echo the rejected stream name in onStatus
// descriptions; without these forms the wire secret would survive
// SanitizeErrorText even though the stored secret does not match verbatim.
func relayErrorSecrets(base, secret string) []string {
	set := make(map[string]struct{}, 12)
	add := func(s string) {
		if s != "" {
			set[s] = struct{}{}
		}
	}
	addQueryTokens := func(q string) {
		if q == "" {
			return
		}
		add(q)
		for _, kv := range strings.Split(q, "&") {
			if kv == "" {
				continue
			}
			add(kv)
			if _, v, ok := strings.Cut(kv, "="); ok {
				add(v)
			}
		}
	}
	add(secret)
	add(url.PathEscape(secret))
	if trimmed := strings.TrimPrefix(secret, "/"); trimmed != secret {
		add(trimmed)
		add(url.PathEscape(trimmed))
	}
	if strings.HasPrefix(secret, "&") {
		add("?" + secret[1:])
	}
	if full, err := BuildPublishURL(base, secret); err == nil {
		if target, err := parsePublishURL(full); err == nil {
			add(target.streamName)
			if name, query, ok := strings.Cut(target.streamName, "?"); ok {
				add(name)
				add(url.PathEscape(name))
				addQueryTokens(query)
			}
		}
		if u, err := url.Parse(full); err == nil {
			addQueryTokens(u.RawQuery)
			escaped := strings.TrimPrefix(u.EscapedPath(), "/")
			if i := strings.IndexByte(escaped, '/'); i >= 0 && i+1 < len(escaped) {
				add(escaped[i+1:])
			}
		}
	}
	if u, err := url.Parse(strings.TrimSpace(base)); err == nil {
		addQueryTokens(u.RawQuery)
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	return out
}
