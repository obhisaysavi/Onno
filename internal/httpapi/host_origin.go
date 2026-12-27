package httpapi

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"

	"github.com/onno-drive/onno/internal/store"
)

// hostOriginMiddleware blocks DNS rebinding and cross-origin browser requests to the local/shared hub.
func (s *Server) hostOriginMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.isAllowedHost(r.Host) {
			writeError(w, http.StatusForbidden, "host_not_allowed", "request Host header is not allowed by this Onno hub", nil)
			return
		}

		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			if !s.isAllowedOrigin(origin) {
				writeError(w, http.StatusForbidden, "origin_not_allowed", "cross-origin requests are not allowed by this Onno hub", nil)
				return
			}
		}

		// Block cross-site browser fetches to API and MCP endpoints.
		if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs == "cross-site" {
			if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" {
				writeError(w, http.StatusForbidden, "origin_not_allowed", "cross-site requests to Onno API are not allowed", nil)
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func extractHostname(hostport string) string {
	h := strings.TrimSpace(hostport)
	if h == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		return strings.ToLower(strings.Trim(host, "[]"))
	}
	return strings.ToLower(strings.Trim(h, "[]"))
}

func (s *Server) isAllowedHost(hostHeader string) bool {
	host := extractHostname(hostHeader)
	if host == "" {
		return false
	}

	// Always allow loopback hosts.
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil && addr.IsLoopback() {
		return true
	}

	// Allow explicitly configured hub domain.
	if s.cfg.Domain != "" && strings.EqualFold(host, strings.TrimSpace(s.cfg.Domain)) {
		return true
	}

	// Allow listen address host if explicitly bound (e.g. specific IP).
	if listenHost := extractHostname(s.cfg.ListenAddr); listenHost != "" && listenHost != "0.0.0.0" && listenHost != "::" {
		if strings.EqualFold(host, listenHost) {
			return true
		}
	}

	// Check dynamic sharing state and non-loopback listen config.
	sharing := s.CurrentSharingConfig()
	sharingEnabled := sharing.Mode != "" && sharing.Mode != store.SharingModeOff
	if !sharingEnabled && IsLoopbackListenAddr(s.cfg.ListenAddr) {
		return false
	}

	if sharing.Domain != "" && strings.EqualFold(host, extractHostname(sharing.Domain)) {
		return true
	}
	if sharing.PublicURL != "" {
		if u, err := url.Parse(sharing.PublicURL); err == nil && strings.EqualFold(host, extractHostname(u.Host)) {
			return true
		}
	}

	// Allow local machine hostname and discovered LAN/Tailscale IPs when sharing or non-loopback.
	if hn, err := os.Hostname(); err == nil && hn != "" {
		if strings.EqualFold(host, hn) || strings.EqualFold(host, hn+".local") {
			return true
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		for _, ip := range DiscoverLANIPs() {
			if lanAddr, ok := netip.AddrFromSlice(ip); ok && lanAddr.Unmap() == addr.Unmap() {
				return true
			}
		}
	}
	// Allow Tailscale MagicDNS (*.ts.net) when in tailscale sharing mode.
	if sharing.Mode == store.SharingModeTailscale && strings.HasSuffix(host, ".ts.net") {
		return true
	}

	return false
}

func (s *Server) isAllowedOrigin(origin string) bool {
	if origin == "null" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return s.isAllowedHost(u.Host)
}
