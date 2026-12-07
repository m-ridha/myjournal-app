package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
)

const (
	// MaxRequestBodyBytes caps POST /mcp payloads at 1 MiB.
	MaxRequestBodyBytes = 1 << 20

	mediaTypeJSON         = "application/json"
	mediaTypeJSONWildcard = "application/*"
	mediaTypeEventStream  = "text/event-stream"
	mediaTypeTextWildcard = "text/*"
	mediaTypeAny          = "*/*"

	acceptSpecWildcard = 1
	acceptSpecType     = 2
	acceptSpecExact    = 3
)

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
		writeOAuthError(w, http.StatusForbidden, errCodeCrossOriginForbidden, errDescOriginNotAllowed)
		return
	}

	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeOAuthError(w, http.StatusMethodNotAllowed, errCodeMethodNotAllowed, errDescMethodNotAllowed)
		return
	}

	token, ok := s.authenticate(w, r)
	if !ok {
		return
	}

	if s.userLimiter != nil {
		if allowed, retryAfter := s.userLimiter.Allow(token.Session.ProviderID, token.Session.AccountID); !allowed {
			writeRateLimited(w, retryAfter, errCodeTemporarilyUnavailable, errDescRateLimitExceeded)
			return
		}
	}

	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != mediaTypeJSON {
		writeOAuthError(w, http.StatusUnsupportedMediaType, errCodeUnsupportedMediaType, errDescInvalidJSONContentType)
		return
	}

	if !acceptsMCPStreamable(r.Header.Values("Accept")) {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidRequest, errDescInvalidAcceptHeader)
		return
	}

	if s.serviceFactory == nil {
		writeOAuthError(w, http.StatusInternalServerError, errCodeServerError, errDescJournalServiceUnavailable)
		return
	}
	service, err := s.serviceFactory(r.Context(), token.Session)
	if err != nil {
		if errors.Is(err, journal.ErrUnavailable) || errors.Is(err, context.DeadlineExceeded) {
			writeOAuthError(w, http.StatusServiceUnavailable, errCodeTemporarilyUnavailable, errDescStorageUnavailable)
			return
		}
		s.writeUnauthorized(w)
		return
	}

	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxRequestBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeOAuthError(w, http.StatusRequestEntityTooLarge, errCodeRequestTooLarge, errDescRequestTooLarge)
		} else {
			writeOAuthError(w, http.StatusBadRequest, errCodeInvalidRequest, errDescUnableToReadBody)
		}
		return
	}
	if CheckUnpairedJSONSurrogates(payload) != nil {
		writeOAuthError(w, http.StatusBadRequest, errCodeInvalidRequest, errDescInvalidRequestUnicode)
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
	writeOAuthError(w, http.StatusUnauthorized, errCodeUnauthorized, errDescAuthenticationRequired)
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

func acceptsMCPStreamable(values []string) bool {
	var jsonSpec, streamSpec int
	var jsonQ, streamQ float64
	for _, value := range values {
		for _, raw := range splitMediaRanges(value) {
			token := strings.TrimSpace(raw)
			if token == "" {
				continue
			}
			mediaType, params, err := mime.ParseMediaType(token)
			if err != nil {
				continue
			}
			qVal, hasQ := params["q"]
			q := 1.0
			if hasQ {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(qVal), 64)
				if err != nil || math.IsNaN(parsed) || parsed < 0 || parsed > 1 {
					continue
				}
				q = parsed
			}
			switch mediaType {
			case mediaTypeJSON:
				jsonSpec, jsonQ = bestAcceptMatch(jsonSpec, jsonQ, acceptSpecExact, q)
			case mediaTypeJSONWildcard:
				jsonSpec, jsonQ = bestAcceptMatch(jsonSpec, jsonQ, acceptSpecType, q)
			case mediaTypeEventStream:
				streamSpec, streamQ = bestAcceptMatch(streamSpec, streamQ, acceptSpecExact, q)
			case mediaTypeTextWildcard:
				streamSpec, streamQ = bestAcceptMatch(streamSpec, streamQ, acceptSpecType, q)
			case mediaTypeAny:
				jsonSpec, jsonQ = bestAcceptMatch(jsonSpec, jsonQ, acceptSpecWildcard, q)
				streamSpec, streamQ = bestAcceptMatch(streamSpec, streamQ, acceptSpecWildcard, q)
			}
		}
	}
	return jsonSpec > 0 && jsonQ > 0 && streamSpec > 0 && streamQ > 0
}

func bestAcceptMatch(currentSpec int, currentQ float64, spec int, q float64) (int, float64) {
	if spec > currentSpec || (spec == currentSpec && q > currentQ) {
		return spec, q
	}
	return currentSpec, currentQ
}

func splitMediaRanges(value string) []string {
	var ranges []string
	start := 0
	inQuotes := false
	escaped := false
	for i := 0; i < len(value); i++ {
		c := value[i]
		if escaped {
			escaped = false
			continue
		}
		if inQuotes && c == '\\' {
			escaped = true
			continue
		}
		if c == '"' {
			inQuotes = !inQuotes
			continue
		}
		if c == ',' && !inQuotes {
			ranges = append(ranges, value[start:i])
			start = i + 1
		}
	}
	ranges = append(ranges, value[start:])
	return ranges
}
