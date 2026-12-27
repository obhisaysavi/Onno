package httpapi

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/onno-drive/onno/internal/auth"
)

const (
	sessionCookieName = "onno_session"
	csrfHeaderName    = "X-Onno-CSRF"
)

type ctxKey int

const principalCtxKey ctxKey = 1

func withPrincipal(ctx context.Context, p *auth.Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey, p)
}

func principalFrom(r *http.Request) *auth.Principal {
	p, _ := r.Context().Value(principalCtxKey).(*auth.Principal)
	return p
}

func (s *Server) isTrustedProxy(r *http.Request) bool {
	if !s.behindProxy || len(s.trustedProxies) == 0 {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return false
	}
	for _, pfx := range s.trustedProxies {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

// clientIP extracts the client IP, honouring X-Forwarded-For only from configured trusted proxies.
func (s *Server) clientIP(r *http.Request) string {
	if s.isTrustedProxy(r) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if first != "" {
				return first
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}

// isRequestHTTPS returns true when served over TLS or behind a trusted proxy sending X-Forwarded-Proto: https.
func (s *Server) isRequestHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if s.isTrustedProxy(r) && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return true
	}
	return false
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, rawToken string, expiresAt time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isRequestHTTPS(r),
		Expires:  expiresAt,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isRequestHTTPS(r),
		MaxAge:   -1,
	})
}

func isStateChangingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var principal *auth.Principal
		var err error

		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(authHeader, "Bearer ") {
			raw := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			principal, err = s.auth.AuthenticateBearer(r.Context(), raw)
			if err != nil {
				writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired bearer token", nil)
				return
			}
			// Enforce per-token rate limit on bearer tokens.
			if allowed, retryAfter := s.limiter.Allow(principal.Token.ID, principal.Token.TokenType, isStateChangingMethod(r.Method)); !allowed {
				w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
				writeError(w, http.StatusTooManyRequests, "rate_limited", "token rate limit exceeded", map[string]any{
					"retry_after_seconds": int(retryAfter.Seconds()),
				})
				return
			}
			s.recordDeviceSeen(principal, "")
		} else if c, cErr := r.Cookie(sessionCookieName); cErr == nil && c.Value != "" {
			principal, err = s.auth.AuthenticateSession(r.Context(), c.Value)
			if err != nil {
				writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired session", nil)
				return
			}
			// Require CSRF header on all state-changing cookie-authenticated requests.
			if isStateChangingMethod(r.Method) {
				provided := r.Header.Get(csrfHeaderName)
				if provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(principal.CSRFToken)) != 1 {
					writeError(w, http.StatusForbidden, "csrf_invalid", "missing or invalid X-Onno-CSRF header", nil)
					return
				}
			}
		} else {
			writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required", nil)
			return
		}

		next(w, r.WithContext(withPrincipal(r.Context(), principal)))
	}
}

func (s *Server) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		p := principalFrom(r)
		if p == nil || !p.IsSession {
			writeError(w, http.StatusForbidden, "forbidden", "web session required", nil)
			return
		}
		next(w, r)
	})
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		p := principalFrom(r)
		if !p.IsAdminSession() {
			writeError(w, http.StatusForbidden, "forbidden", "admin web session required", nil)
			return
		}
		next(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

// Flush forwards http.Flusher for SSE streaming responses.
func (sr *statusRecorder) Flush() {
	if fl, ok := sr.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController.
func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

// loggingMiddleware logs method, path, status, and duration without ever logging headers, cookies, or bodies.
func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.logger.Info("http_request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}
