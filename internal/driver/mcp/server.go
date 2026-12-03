package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
)

// MaxRequestBodyBytes caps POST /mcp payloads at 1 MiB.
const MaxRequestBodyBytes = 1 << 20

// Server handles authenticated stateless Streamable HTTP MCP requests on /mcp.
type Server struct {
	baseURL        string
	resourceURL    string
	allowedOrigin  string
	codec          Codec
	catalog        connection.Catalog
	serviceFactory ServiceFactory
	userLimiter    *UserLimiter
	now            func() time.Time
	sdkHandler     http.Handler
}

var _ http.Handler = (*Server)(nil)

// NewServer constructs the /mcp HTTP handler with Origin checks, Bearer auth,
// per-user rate limiting, 1 MiB + Unicode validation, and stateless go-sdk transport.
func NewServer(baseURL, version string, codec Codec, catalog connection.Catalog, serviceFactory ServiceFactory, userLimiter *UserLimiter, clk journal.Clock) *Server {
	normalized := strings.TrimRight(baseURL, "/")
	allowedOrigin, _ := canonicalOrigin(normalized)
	now := time.Now
	if clk != nil {
		now = clk.Now
	}

	mcpServer := newMCPServer(version, clk)
	sdkHandler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server {
			return mcpServer
		},
		&mcp.StreamableHTTPOptions{
			Stateless:                    true,
			JSONResponse:                 true,
			MaxRequestBodyBytes:          MaxRequestBodyBytes,
			PropagateRequestCancellation: true,
		},
	)

	return &Server{
		baseURL:        normalized,
		resourceURL:    normalized + "/mcp",
		allowedOrigin:  allowedOrigin,
		codec:          codec,
		catalog:        catalog,
		serviceFactory: serviceFactory,
		userLimiter:    userLimiter,
		now:            now,
		sdkHandler:     sdkHandler,
	}
}

// ServeHTTP enforces Origin validation, POST-only method handling, Bearer token
// authorization, per-user rate limiting, and body size/Unicode validation before dispatching.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.allowOrigin(r) {
		writeJSONMessage(w, http.StatusForbidden, "origin not allowed")
		return
	}

	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	token, ok := s.authenticate(w, r)
	if !ok {
		return
	}

	if s.userLimiter != nil {
		if allowed, retryAfter := s.userLimiter.Allow(token.Session.ProviderID, token.Session.AccountID); !allowed {
			writeRateLimited(w, retryAfter, "temporarily_unavailable", "rate limit exceeded")
			return
		}
	}

	if s.serviceFactory == nil {
		writeJSONMessage(w, http.StatusInternalServerError, "journal service unavailable")
		return
	}
	service, err := s.serviceFactory(r.Context(), token.Session)
	if err != nil {
		if errors.Is(err, journal.ErrUnavailable) || errors.Is(err, context.DeadlineExceeded) {
			writeJSONMessage(w, http.StatusServiceUnavailable, "journal storage is temporarily unavailable")
			return
		}
		s.writeUnauthorized(w)
		return
	}

	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxRequestBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSONMessage(w, http.StatusRequestEntityTooLarge, "request body exceeds maximum size")
		} else {
			writeJSONMessage(w, http.StatusBadRequest, "unable to read request body")
		}
		return
	}
	if CheckUnpairedJSONSurrogates(payload) != nil {
		writeJSONMessage(w, http.StatusBadRequest, "request contains invalid UTF-8 or unpaired UTF-16 surrogates")
		return
	}

	r = r.WithContext(withJournalService(r.Context(), service))
	r.Body = io.NopCloser(bytes.NewReader(payload))
	s.sdkHandler.ServeHTTP(w, r)
}

func (s *Server) allowOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 || s.allowedOrigin == "" {
		return false
	}
	origin, ok := canonicalOrigin(origins[0])
	return ok && origin == s.allowedOrigin
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (connection.MCPAccessToken, bool) {
	rawBearer, ok := extractBearerToken(r.Header.Values("Authorization"))
	if !ok || s.codec == nil {
		s.writeUnauthorized(w)
		return connection.MCPAccessToken{}, false
	}

	token, err := s.codec.DecodeMCPAccessToken(rawBearer)
	if err != nil || !token.ValidAt(s.now()) || token.Resource != s.resourceURL {
		s.writeUnauthorized(w)
		return connection.MCPAccessToken{}, false
	}

	if s.catalog == nil {
		s.writeUnauthorized(w)
		return connection.MCPAccessToken{}, false
	}
	if _, active := s.catalog.Lookup(token.Session.ProviderID); !active {
		s.writeUnauthorized(w)
		return connection.MCPAccessToken{}, false
	}

	return token, true
}

func (s *Server) writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource"`, s.baseURL))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSONMessage(w, http.StatusUnauthorized, "authentication required")
}

func extractBearerToken(headers []string) (string, bool) {
	if len(headers) != 1 {
		return "", false
	}
	scheme, token, found := strings.Cut(strings.TrimSpace(headers[0]), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", false
	}
	return token, true
}

func canonicalOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	if (scheme == "https" && u.Port() == "443") || (scheme == "http" && u.Port() == "80") {
		hostname := strings.ToLower(u.Hostname())
		if strings.Contains(hostname, ":") {
			hostname = "[" + hostname + "]"
		}
		host = hostname
	}
	return scheme + "://" + host, true
}

func writeJSONMessage(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Message string `json:"message"`
	}{Message: message})
}
