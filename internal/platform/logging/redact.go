package logging

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

var (
	// Match user info independently of URL parsing, including malformed URLs
	// returned in url.Error. Do not treat an @ in a query value as user info.
	userInfo       = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/?#\s"'<>]+@`)
	assignment     = regexp.MustCompile(`([?&#;]|\b)([A-Za-z0-9_%.-]+)=(\[REDACTED\]|"[^"\r\n]*"|'[^'\r\n]*'|[^?&#;\s"'<>\]\}]+)`)
	header         = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization|cookie|set-cookie)["']?\s*[:=][ \t]*(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\r\n]*(?:\r?\n[ \t]+[^\r\n]*)*)`)
	bearer         = regexp.MustCompile(`(?i)\bbearer[ \t]+[A-Za-z0-9._~+/=%-]+`)
	webURL         = regexp.MustCompile(`(?i)(?:https?|udp)://[^\s"'<>\}]+`)
	pathKey        = regexp.MustCompile(`(?i)(/(?:passkey|token)/)[^/?#]+`)
	beforeAnnounce = regexp.MustCompile(`(?i)/([A-Za-z0-9_-]{16,})(/announce(?:\.[A-Za-z0-9]+)?(?:/|$))`)
	afterAnnounce  = regexp.MustCompile(`(?i)(/announce(?:\.[A-Za-z0-9]+)?/)[^/?#]+`)
	setup          = regexp.MustCompile(`(?i)(/setup#t=)(?:\[REDACTED\]|[^&#\s"'<>\]\}]+)`)
)

func sensitiveKey(key string) bool {
	switch strings.ToLower(key) {
	case "authorization", "proxy-authorization", "cookie", "set-cookie",
		"api-key", "apikey", "api_key", "x-api-key", "x-plex-token", "plextoken",
		"passkey", "authkey", "token", "access_token", "accesstoken", "refresh_token", "refreshtoken", "id_token", "client_secret", "clientsecret",
		"password", "passwd", "secret", "session", "session_token", "bonnyread_session", "bonnyread_setup", "bonnyread_oidc",
		"panic_val":
		return true
	}
	return false
}

// Scrub removes credentials from free text, including error strings, before
// they can be encoded or passed to a secondary system log.
func Scrub(value string) string {
	if strings.HasPrefix(value, "http: panic serving ") {
		// net/http renders arbitrary recovered values before calling ErrorLog.
		// Keep the stack and discard the intervening panic text.
		if stack := strings.LastIndex(value, "\ngoroutine "); stack >= 0 {
			return "http: panic serving request: " + metrics.Marker + Scrub(value[stack:])
		}
		return "http: panic serving request: " + metrics.Marker
	}
	if strings.Contains(value, "://") {
		value = webURL.ReplaceAllStringFunc(value, scrubURLPath)
		value = userInfo.ReplaceAllString(value, "${1}"+metrics.Marker+"@")
	}
	if strings.Contains(value, "=") {
		value = setup.ReplaceAllString(value, "${1}"+metrics.Marker)
		value = assignment.ReplaceAllStringFunc(value, scrubAssignment)
	}
	lower := strings.ToLower(value)
	if strings.Contains(lower, "authorization") || strings.Contains(lower, "cookie") {
		value = header.ReplaceAllString(value, "${1}: "+metrics.Marker)
	}
	if strings.Contains(lower, "bearer") {
		value = bearer.ReplaceAllString(value, "Bearer "+metrics.Marker)
	}
	return metrics.Secrets.String(value)
}

func scrubAssignment(field string) string {
	name, _, _ := strings.Cut(field, "=")
	decoded, err := url.QueryUnescape(strings.TrimLeft(name, "?&#;"))
	if err == nil && sensitiveKey(decoded) {
		return name + "=" + metrics.Marker
	}
	return field
}

func scrubURLPath(raw string) string {
	// Scrub only the path, preserving public query parameters and fragments.
	scheme := strings.Index(raw, "://") + 3
	end := strings.IndexAny(raw[scheme:], "?#")
	if end == -1 {
		end = len(raw)
	} else {
		end += scheme
	}
	start := strings.IndexByte(raw[scheme:end], '/')
	if start == -1 {
		return raw
	}
	start += scheme
	path := raw[start:end]
	path = pathKey.ReplaceAllString(path, "${1}"+metrics.Marker)
	path = beforeAnnounce.ReplaceAllString(path, "/"+metrics.Marker+"${2}")
	path = afterAnnounce.ReplaceAllString(path, "${1}"+metrics.Marker)
	return raw[:start] + path + raw[end:]
}
