package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/drive"
)

// RateLimiter checks per-token read/write rate limits.
type RateLimiter interface {
	Allow(tokenID, tokenType string, isWrite bool) (bool, time.Duration)
}

// HandlerOptions configures the MCP Streamable HTTP handler.
type HandlerOptions struct {
	Version     string
	RateLimiter RateLimiter
	Clock       func() time.Time
	ClientIPFn  func(*http.Request) string
}

type activeStream struct {
	id      uint64
	userID  string
	tokenID string
	cancel  context.CancelFunc
}

// Handler serves MCP JSON-RPC 2.0 over Streamable HTTP (POST /mcp and GET /mcp SSE).
type Handler struct {
	auth     *auth.Service
	drive    *drive.Service
	limiter  RateLimiter
	version  string
	now      func() time.Time
	clientIP func(*http.Request) string

	streamMu     sync.RWMutex
	nextStreamID uint64
	streams      map[uint64]*activeStream
}

// NewHandler creates an MCP Streamable HTTP handler backed by authSvc and driveSvc.
func NewHandler(authSvc *auth.Service, driveSvc *drive.Service, opts HandlerOptions) *Handler {
	ver := opts.Version
	if ver == "" {
		ver = "0.1.0-dev"
	}
	nowFn := opts.Clock
	if nowFn == nil {
		nowFn = time.Now
	}
	ipFn := opts.ClientIPFn
	if ipFn == nil {
		ipFn = defaultClientIP
	}
	return &Handler{
		auth:     authSvc,
		drive:    driveSvc,
		limiter:  opts.RateLimiter,
		version:  ver,
		now:      nowFn,
		clientIP: ipFn,
		streams:  make(map[uint64]*activeStream),
	}
}

func defaultClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}

// RevokeToken immediately closes all active MCP SSE streams authenticated with tokenID.
func (h *Handler) RevokeToken(tokenID string) {
	if tokenID == "" {
		return
	}
	h.streamMu.RLock()
	var cancels []context.CancelFunc
	for _, s := range h.streams {
		if s.tokenID == tokenID {
			cancels = append(cancels, s.cancel)
		}
	}
	h.streamMu.RUnlock()
	for _, c := range cancels {
		c()
	}
}

// RevokeUser immediately closes all active MCP SSE streams belonging to userID.
func (h *Handler) RevokeUser(userID string) {
	if userID == "" {
		return
	}
	h.streamMu.RLock()
	var cancels []context.CancelFunc
	for _, s := range h.streams {
		if s.userID == userID {
			cancels = append(cancels, s.cancel)
		}
	}
	h.streamMu.RUnlock()
	for _, c := range cancels {
		c()
	}
}

func (h *Handler) registerStream(parentCtx context.Context, p *auth.Principal) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parentCtx)

	var userID, tokenID string
	if p != nil {
		userID = p.User.ID
		if p.Token != nil {
			tokenID = p.Token.ID
		}
	}

	h.streamMu.Lock()
	h.nextStreamID++
	id := h.nextStreamID
	h.streams[id] = &activeStream{
		id:      id,
		userID:  userID,
		tokenID: tokenID,
		cancel:  cancel,
	}
	h.streamMu.Unlock()

	var expiryTimer *time.Timer
	if p != nil && p.Token != nil && p.Token.ExpiresAt != nil {
		remaining := p.Token.ExpiresAt.Sub(h.now().UTC())
		if remaining <= 0 {
			cancel()
		} else {
			expiryTimer = time.AfterFunc(remaining, cancel)
		}
	}

	var closeOnce sync.Once
	cleanup := func() {
		closeOnce.Do(func() {
			if expiryTimer != nil {
				expiryTimer.Stop()
			}
			cancel()
			h.streamMu.Lock()
			delete(h.streams, id)
			h.streamMu.Unlock()
		})
	}
	return ctx, cleanup
}

// ServeHTTP dispatches Streamable HTTP requests for /mcp (POST and GET).
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.authenticateBearer(w, r)
	if !ok {
		return
	}

	switch r.Method {
	case http.MethodPost:
		h.handlePost(w, r, principal)
	case http.MethodGet:
		h.handleGetSSE(w, r, principal)
	case http.MethodDelete:
		// MCP Streamable HTTP session termination.
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		writeHTTPError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	}
}

func (h *Handler) authenticateBearer(w http.ResponseWriter, r *http.Request) (*auth.Principal, bool) {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(authHeader, "Bearer ") {
		writeHTTPError(w, http.StatusUnauthorized, "unauthorized", "Authorization: Bearer token required")
		return nil, false
	}
	raw := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
	if raw == "" {
		writeHTTPError(w, http.StatusUnauthorized, "unauthorized", "Authorization: Bearer token required")
		return nil, false
	}
	principal, err := h.auth.AuthenticateBearer(r.Context(), raw)
	if err != nil {
		writeHTTPError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired bearer token")
		return nil, false
	}
	return principal, true
}

func (h *Handler) checkRateLimit(w http.ResponseWriter, p *auth.Principal, isWrite bool) bool {
	if h.limiter == nil || p == nil || p.Token == nil {
		return true
	}
	allowed, retryAfter := h.limiter.Allow(p.Token.ID, p.Token.TokenType, isWrite)
	if !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
		writeHTTPError(w, http.StatusTooManyRequests, "rate_limited", "token rate limit exceeded")
		return false
	}
	return true
}

func (h *Handler) handleGetSSE(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	if !h.checkRateLimit(w, p, false) {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeHTTPError(w, http.StatusInternalServerError, "streaming_unsupported", "SSE streaming unsupported")
		return
	}

	streamCtx, cleanup := h.registerStream(r.Context(), p)
	defer cleanup()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-streamCtx.Done():
			return
		case <-heartbeat.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func (h *Handler) handlePost(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxHTTPBodyBytes+1))
	if err != nil {
		writeJSONRPC(w, http.StatusBadRequest, JSONRPCResponse{
			JSONRPC: "2.0",
			Error:   &JSONRPCError{Code: CodeParseError, Message: "failed to read request body"},
		}, false)
		return
	}
	if len(body) > maxHTTPBodyBytes {
		writeHTTPError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum size")
		return
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		writeJSONRPC(w, http.StatusBadRequest, JSONRPCResponse{
			JSONRPC: "2.0",
			Error:   &JSONRPCError{Code: CodeParseError, Message: "empty JSON-RPC request"},
		}, false)
		return
	}

	wantsSSE := prefersSSE(r.Header.Get("Accept"))
	ip := h.clientIP(r)

	// Support JSON-RPC batch arrays as well as single request objects.
	if trimmed[0] == '[' {
		var batch []JSONRPCRequest
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			writeJSONRPC(w, http.StatusBadRequest, JSONRPCResponse{
				JSONRPC: "2.0",
				Error:   &JSONRPCError{Code: CodeParseError, Message: "invalid JSON-RPC batch"},
			}, wantsSSE)
			return
		}
		if len(batch) == 0 {
			writeJSONRPC(w, http.StatusBadRequest, JSONRPCResponse{
				JSONRPC: "2.0",
				Error:   &JSONRPCError{Code: CodeInvalidRequest, Message: "empty JSON-RPC batch"},
			}, wantsSSE)
			return
		}
		responses := make([]JSONRPCResponse, 0, len(batch))
		for i := range batch {
			if !h.checkRateLimit(w, p, requestIsWrite(&batch[i])) {
				return
			}
			resp, hasResp := h.dispatchRequest(r.Context(), w, p, &batch[i], ip)
			if hasResp {
				responses = append(responses, resp)
			}
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSONRPC(w, http.StatusOK, responses, wantsSSE)
		return
	}

	var req JSONRPCRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		writeJSONRPC(w, http.StatusBadRequest, JSONRPCResponse{
			JSONRPC: "2.0",
			Error:   &JSONRPCError{Code: CodeParseError, Message: "invalid JSON-RPC payload"},
		}, wantsSSE)
		return
	}

	if !h.checkRateLimit(w, p, requestIsWrite(&req)) {
		return
	}

	resp, hasResp := h.dispatchRequest(r.Context(), w, p, &req, ip)
	if !hasResp {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSONRPC(w, http.StatusOK, resp, wantsSSE)
}

func requestIsWrite(req *JSONRPCRequest) bool {
	if req == nil || req.Method != "tools/call" {
		return false
	}
	var params CallToolParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return false
	}
	return isWriteTool(params.Name)
}

func (h *Handler) dispatchRequest(ctx context.Context, w http.ResponseWriter, p *auth.Principal, req *JSONRPCRequest, ip string) (JSONRPCResponse, bool) {
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		if req.IsNotification() {
			return JSONRPCResponse{}, false
		}
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &JSONRPCError{Code: CodeInvalidRequest, Message: "jsonrpc must be '2.0'"},
		}, true
	}

	switch req.Method {
	case "initialize":
		var params InitializeParams
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		if w != nil && w.Header().Get("Mcp-Session-Id") == "" {
			w.Header().Set("Mcp-Session-Id", uuid.NewString())
		}
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: InitializeResult{
				ProtocolVersion: ProtocolVersion,
				Capabilities: ServerCapabilities{
					Tools: &ToolsCapability{ListChanged: false},
				},
				ServerInfo: EntityInfo{
					Name:    "onno",
					Version: h.version,
				},
				Instructions: UntrustedDataWarning,
			},
		}, true

	case "notifications/initialized", "notifications/cancelled":
		return JSONRPCResponse{}, false

	case "ping":
		if req.IsNotification() {
			return JSONRPCResponse{}, false
		}
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}, true

	case "tools/list":
		if req.IsNotification() {
			return JSONRPCResponse{}, false
		}
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  ListToolsResult{Tools: ToolDefinitions()},
		}, true

	case "tools/call":
		if req.IsNotification() {
			return JSONRPCResponse{}, false
		}
		var params CallToolParams
		if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
			return JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &JSONRPCError{Code: CodeInvalidParams, Message: "tools/call requires params.name"},
			}, true
		}
		result := h.callTool(ctx, p, params.Name, params.Arguments, ip)
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  result,
		}, true

	default:
		if req.IsNotification() {
			return JSONRPCResponse{}, false
		}
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &JSONRPCError{Code: CodeMethodNotFound, Message: fmt.Sprintf("method %q not found", req.Method)},
		}, true
	}
}

func prefersSSE(accept string) bool {
	if accept == "" {
		return false
	}
	lower := strings.ToLower(accept)
	return strings.Contains(lower, "text/event-stream") &&
		!strings.Contains(lower, "application/json") &&
		!strings.Contains(lower, "*/*")
}

func writeJSONRPC(w http.ResponseWriter, status int, payload any, asSSE bool) {
	raw, err := json.Marshal(payload)
	if err != nil {
		writeHTTPError(w, http.StatusInternalServerError, "internal_error", "failed to encode JSON-RPC response")
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if asSSE {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", raw)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
	_, _ = w.Write([]byte("\n"))
}

func writeHTTPError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}
