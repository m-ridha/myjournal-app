package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driven/provider/local"
	"myjournal-app/internal/driven/session"
	"myjournal-app/internal/testutil"
)

type bearerRoundTripper struct {
	token string
	base  http.RoundTripper
}

func (rt bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	cloned.Header.Set("Authorization", "Bearer "+rt.token)
	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(cloned)
}

func newTestMCPServer(t *testing.T, clk journal.Clock, baseURL string, factory ServiceFactory) (*Server, *session.Codec, *connection.Registry) {
	t.Helper()
	codec := session.NewCodec("0123456789abcdef0123456789abcdef")
	prov := local.New(testutil.LocalBaseURL, t.TempDir())
	registry := connection.NewRegistry(prov)
	if factory == nil {
		factory = func(ctx context.Context, current connection.Session) (JournalService, error) {
			p, ok := registry.Get(current.ProviderID)
			if !ok {
				return nil, journal.ErrAuthRequired
			}
			store, err := p.Store(ctx, current.Connection)
			if err != nil {
				return nil, err
			}
			return journal.NewService(store, clk), nil
		}
	}
	srv := NewServer(baseURL, "test-v1", codec, registry, factory, NewUserLimiter(clk), clk)
	return srv, codec, registry
}

func issueTestAccessToken(t *testing.T, codec *session.Codec, baseURL, providerID, accountID string, issuedAt, expiresAt time.Time) string {
	t.Helper()
	token, err := codec.EncodeMCPAccessToken(connection.MCPAccessToken{
		Session: connection.Session{
			Connection: connection.Connection{
				ProviderID:   providerID,
				AccountID:    accountID,
				AccountEmail: "dev@localhost",
				Credentials:  "local-dev-user",
			},
			IssuedAt: issuedAt,
		},
		ClientID:  "client-1",
		Resource:  strings.TrimRight(baseURL, "/") + "/mcp",
		ExpiresAt: expiresAt,
	})
	require.NoError(t, err)
	return token
}

func TestServerStreamableHTTPTransportRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	clk := &testutil.StubClock{Time: now}

	var srv *Server
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(httpSrv.Close)

	var codec *session.Codec
	srv, codec, _ = newTestMCPServer(t, clk, httpSrv.URL, nil)

	accessToken := issueTestAccessToken(t, codec, httpSrv.URL, connection.LocalID, "dev", now, now.Add(time.Hour))

	client := mcp.NewClient(&mcp.Implementation{Name: "test-http-client", Version: "1.0.0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: httpSrv.URL,
		HTTPClient: &http.Client{
			Transport: bearerRoundTripper{token: accessToken},
		},
	}

	sess, err := client.Connect(context.Background(), transport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	saveRes, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "save_entry",
		Arguments: map[string]any{"date": "2026-12-02", "text": "Hello over HTTP"},
	})
	require.NoError(t, err)
	assert.False(t, saveRes.IsError)

	getRes, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_entry",
		Arguments: map[string]any{"date": "2026-12-02"},
	})
	require.NoError(t, err)
	assert.False(t, getRes.IsError)

	var out entryOutput
	require.NoError(t, json.Unmarshal([]byte(getRes.Content[0].(*mcp.TextContent).Text), &out))
	assert.Equal(t, "Hello over HTTP", out.Text)
}

func TestServerSecurityAndProtocolGuards(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	clk := &testutil.StubClock{Time: now}
	srv, codec, _ := newTestMCPServer(t, clk, "https://myjournal.ink", nil)

	validToken := issueTestAccessToken(t, codec, "https://myjournal.ink", connection.LocalID, "dev", now, now.Add(time.Hour))
	expiredToken := issueTestAccessToken(t, codec, "https://myjournal.ink", connection.LocalID, "dev", now.Add(-2*time.Hour), now.Add(-time.Second))
	wrongResourceToken := issueTestAccessToken(t, codec, "https://other.example", connection.LocalID, "dev", now, now.Add(time.Hour))
	wrongProviderToken := issueTestAccessToken(t, codec, "https://myjournal.ink", connection.GoogleID, "sub-1", now, now.Add(time.Hour))

	initPayload := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`

	t.Run("Origin checks", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			origin string
			set    bool
			status int
		}{
			{"absent origin permitted", "", false, http.StatusOK},
			{"exact APP_BASE_URL origin permitted", "https://myjournal.ink", true, http.StatusOK},
			{"different origin rejected", "https://evil.example", true, http.StatusForbidden},
			{"null origin rejected", "null", true, http.StatusForbidden},
			{"empty origin header rejected", "", true, http.StatusForbidden},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initPayload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				req.Header.Set("Authorization", "Bearer "+validToken)
				if tc.set {
					req.Header.Set("Origin", tc.origin)
				}
				res := httptest.NewRecorder()
				srv.ServeHTTP(res, req)
				assert.Equal(t, tc.status, res.Code)
				if tc.status == http.StatusForbidden {
					assert.JSONEq(t, `{"error":"cross_origin_forbidden","error_description":"Origin not allowed."}`, res.Body.String())
				}
			})
		}
	})

	t.Run("GET and DELETE return 405 with Allow POST", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodDelete} {
			req := httptest.NewRequest(method, "/mcp", nil)
			res := httptest.NewRecorder()
			srv.ServeHTTP(res, req)
			assert.Equal(t, http.StatusMethodNotAllowed, res.Code)
			assert.Equal(t, http.MethodPost, res.Header().Get("Allow"))
			assert.Equal(t, "application/json", res.Header().Get("Content-Type"))
			assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))
			assert.JSONEq(t, `{"error":"method_not_allowed","error_description":"Method not allowed."}`, res.Body.String())
		}
	})

	t.Run("Non-JSON Content-Type returns 415 with unified error envelope", func(t *testing.T) {
		ctSrv, ctCodec, _ := newTestMCPServer(t, clk, "https://myjournal.ink", nil)
		tok := issueTestAccessToken(t, ctCodec, "https://myjournal.ink", connection.LocalID, "dev", now, now.Add(time.Hour))
		for _, tc := range []struct {
			name        string
			contentType string
		}{
			{"missing header", ""},
			{"plain text", "text/plain"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initPayload))
				req.Header.Set("Authorization", "Bearer "+tok)
				if tc.contentType != "" {
					req.Header.Set("Content-Type", tc.contentType)
				}
				res := httptest.NewRecorder()
				ctSrv.ServeHTTP(res, req)
				assert.Equal(t, http.StatusUnsupportedMediaType, res.Code)
				assert.Equal(t, "application/json", res.Header().Get("Content-Type"))
				assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))
				assert.JSONEq(t, `{"error":"unsupported_media_type","error_description":"Content-Type must be application/json."}`, res.Body.String())
			})
		}
	})

	t.Run("Missing or incomplete Accept header returns 400 with unified error envelope", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			accept     string
			wantStatus int
		}{
			{"missing header", "", http.StatusBadRequest},
			{"json only", "application/json", http.StatusBadRequest},
			{"event-stream only", "text/event-stream", http.StatusBadRequest},
			{"json q=0", "application/json;q=0, text/event-stream", http.StatusBadRequest},
			{"wildcard with json q=0", "*/*, application/json;q=0", http.StatusBadRequest},
			{"wildcard with application/* q=0", "*/*, application/*;q=0", http.StatusBadRequest},
			{"wildcard with event-stream q=0", "*/*, text/event-stream;q=0", http.StatusBadRequest},
			{"wildcard q=0", "*/*;q=0", http.StatusBadRequest},
			{"wildcard", "*/*", http.StatusOK},
			{"parameterized json and event-stream", "application/json; charset=utf-8, text/event-stream", http.StatusOK},
			{"positive q values", "application/json;q=0.5, text/event-stream;q=0.1", http.StatusOK},
			{"quoted comma param does not override wildcard", `*/*, text/plain;note="a,application/json;q=0,b"`, http.StatusOK},
			{"escaped quote inside param does not override wildcard", `*/*, text/plain;note="a\",application/json;q=0,b"`, http.StatusOK},
		} {
			t.Run(tc.name, func(t *testing.T) {
				acceptSrv, acceptCodec, _ := newTestMCPServer(t, clk, "https://myjournal.ink", nil)
				tok := issueTestAccessToken(t, acceptCodec, "https://myjournal.ink", connection.LocalID, "dev", now, now.Add(time.Hour))
				req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initPayload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+tok)
				if tc.accept != "" {
					req.Header.Set("Accept", tc.accept)
				}
				res := httptest.NewRecorder()
				acceptSrv.ServeHTTP(res, req)
				assert.Equal(t, tc.wantStatus, res.Code)
				assert.Equal(t, "application/json", res.Header().Get("Content-Type"))
				if tc.wantStatus == http.StatusBadRequest {
					assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))
					assert.JSONEq(t, `{"error":"invalid_request","error_description":"Accept must include application/json and text/event-stream."}`, res.Body.String())
				}
			})
		}
	})

	t.Run("Bearer auth enforcement", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			header string
		}{
			{"missing header", ""},
			{"non-bearer scheme", "Basic abc"},
			{"tampered token", "Bearer invalid-token"},
			{"expired token", "Bearer " + expiredToken},
			{"wrong resource", "Bearer " + wrongResourceToken},
			{"inactive provider", "Bearer " + wrongProviderToken},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initPayload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				if tc.header != "" {
					req.Header.Set("Authorization", tc.header)
				}
				res := httptest.NewRecorder()
				srv.ServeHTTP(res, req)
				assert.Equal(t, http.StatusUnauthorized, res.Code)
				assert.Equal(t, `Bearer resource_metadata="https://myjournal.ink/.well-known/oauth-protected-resource"`, res.Header().Get("WWW-Authenticate"))
				assert.JSONEq(t, `{"error":"unauthorized","error_description":"Authentication required."}`, res.Body.String())
			})
		}
	})

	t.Run("ServiceFactory ErrAuthRequired maps to 401 and ErrUnavailable to 503", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			err    error
			status int
			body   string
		}{
			{"auth required", journal.ErrAuthRequired, http.StatusUnauthorized, `{"error":"unauthorized","error_description":"Authentication required."}`},
			{"unavailable", journal.ErrUnavailable, http.StatusServiceUnavailable, `{"error":"temporarily_unavailable","error_description":"Journal storage is temporarily unavailable."}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				customSrv, customCodec, _ := newTestMCPServer(t, clk, "https://myjournal.ink", func(context.Context, connection.Session) (JournalService, error) {
					return nil, tc.err
				})
				tok := issueTestAccessToken(t, customCodec, "https://myjournal.ink", connection.LocalID, "dev", now, now.Add(time.Hour))
				req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initPayload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				req.Header.Set("Authorization", "Bearer "+tok)
				res := httptest.NewRecorder()
				customSrv.ServeHTTP(res, req)
				assert.Equal(t, tc.status, res.Code)
				assert.JSONEq(t, tc.body, res.Body.String())
			})
		}
	})

	t.Run("Body size cap 1 MiB and unpaired JSON surrogate rejection", func(t *testing.T) {
		oversized := bytes.Repeat([]byte("a"), MaxRequestBodyBytes+1)
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(oversized))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+validToken)
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, res.Code)
		assert.JSONEq(t, `{"error":"request_too_large","error_description":"Request body exceeds maximum size."}`, res.Body.String())

		for _, payload := range []string{
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"save_entry","arguments":{"date":"2026-12-02","text":"\ud800"}}}`,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"save_entry","arguments":{"date":"2026-12-02","text":"\udc00"}}}`,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"save_entry","arguments":{"date":"2026-12-02","text":"\ud800\u0041"}}}`,
			"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"text\":\"\xff\"}",
		} {
			badReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(payload))
			badReq.Header.Set("Content-Type", "application/json")
			badReq.Header.Set("Accept", "application/json, text/event-stream")
			badReq.Header.Set("Authorization", "Bearer "+validToken)
			badRes := httptest.NewRecorder()
			srv.ServeHTTP(badRes, badReq)
			assert.Equal(t, http.StatusBadRequest, badRes.Code)
			assert.JSONEq(t, `{"error":"invalid_request","error_description":"Request contains invalid UTF-8 or unpaired UTF-16 surrogates."}`, badRes.Body.String())
		}

		// Valid surrogate pair passes Unicode validation and returns JSON response.
		validPair := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"save_entry","arguments":{"date":"2026-12-02","text":"\ud83d\ude42 \\ud800"}}}`
		pairReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(validPair))
		pairReq.Header.Set("Content-Type", "application/json")
		pairReq.Header.Set("Accept", "application/json, text/event-stream")
		pairReq.Header.Set("Authorization", "Bearer "+validToken)
		pairRes := httptest.NewRecorder()
		srv.ServeHTTP(pairRes, pairReq)
		assert.Equal(t, http.StatusOK, pairRes.Code)
		assert.Equal(t, "application/json", pairRes.Header().Get("Content-Type"))
		assert.Empty(t, pairRes.Header().Get("Mcp-Session-Id"))
	})

	t.Run("Per-user rate limiting returns 429 with Retry-After", func(t *testing.T) {
		rateSrv, rateCodec, _ := newTestMCPServer(t, clk, "https://myjournal.ink", nil)
		tok := issueTestAccessToken(t, rateCodec, "https://myjournal.ink", connection.LocalID, "burst-user", now, now.Add(time.Hour))

		for range UserBurst {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initPayload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Authorization", "Bearer "+tok)
			res := httptest.NewRecorder()
			rateSrv.ServeHTTP(res, req)
			require.Equal(t, http.StatusOK, res.Code)
		}

		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initPayload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+tok)
		res := httptest.NewRecorder()
		rateSrv.ServeHTTP(res, req)
		assert.Equal(t, http.StatusTooManyRequests, res.Code)
		assert.Equal(t, "1", res.Header().Get("Retry-After"))
	})
}

func TestAcceptsMCPStreamableAcrossHeaderValues(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values []string
		want   bool
	}{
		{"both required types on separate lines", []string{"application/json;q=0.5", "text/event-stream"}, true},
		{"type wildcards cover both", []string{"application/*", "text/*"}, true},
		{"exact exclusion overrides earlier wildcard", []string{"*/*", "text/event-stream;q=0"}, false},
		{"exact exclusion overrides later wildcard", []string{"text/event-stream;q=0", "*/*"}, false},
		{"exact positive match overrides type exclusion", []string{"application/*;q=0, text/*", "application/json;q=0.2"}, true},
		{"equal specificity keeps positive quality", []string{"application/json;q=0", "application/json;q=0.2, text/event-stream"}, true},
		{"quoted comma and quality on required types", []string{`application/json;note="a,b";q="0.5", text/event-stream`}, true},
		{"zero quality after quoted comma", []string{`*/*, application/json;note="a,b";q=0`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, acceptsMCPStreamable(tc.values))
		})
	}
}

func TestAcceptsMCPStreamableIgnoresInvalidQuality(t *testing.T) {
	for _, invalid := range []string{"nope", "NaN", "1.01", "-0.1"} {
		t.Run(invalid, func(t *testing.T) {
			badRange := "application/json;q=" + invalid
			assert.False(t, acceptsMCPStreamable([]string{badRange, "text/event-stream"}))
			assert.True(t, acceptsMCPStreamable([]string{badRange, "application/*, text/event-stream"}))
		})
	}
}
