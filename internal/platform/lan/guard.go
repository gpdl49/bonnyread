package lan

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// guard is the DNS-rebinding protection for the desktop listener: a page on
// another site whose name resolves to this machine reaches the server with
// its own name in Host and Origin. Requests are served only when Host is an
// IP literal or a name this server answers to, and when Origin, if sent,
// names such a host too. Native clients send no Origin.
func (m *Manager) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.hostAllowed(r.Host) {
			writeProblem(w, http.StatusMisdirectedRequest, "host_not_allowed", "Misdirected request",
				"This server does not answer to that host name.")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Host == "" || !m.hostAllowed(u.Host) {
				writeProblem(w, http.StatusForbidden, "origin_not_allowed", "Origin not allowed",
					"Requests from that origin are not accepted.")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (m *Manager) hostAllowed(hostport string) bool {
	if hostport == "" {
		return true // HTTP/1.0 without Host; nothing for a rebinding page to forge.
	}
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	host = strings.ToLower(host)
	for _, name := range m.names {
		if host == name {
			return true
		}
	}
	return false
}

func writeProblem(w http.ResponseWriter, status int, code, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"type":"https://bonnyread.dev/problems/` + code + `","title":"` + title +
		`","status":` + strconv.Itoa(status) + `,"code":"` + code + `","detail":"` + detail + `"}`))
}
