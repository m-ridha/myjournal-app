package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"myjournal-app/internal/config"
	"myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driven/provider/local"
	"myjournal-app/internal/driven/session"
	"myjournal-app/internal/testutil"
)

func TestNewRouterRoutingSecurityAndDelegation(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	clk := &testutil.StubClock{Time: now}
	codec := session.NewCodec("0123456789abcdef0123456789abcdef")
	registry := connection.NewRegistry(local.New(testutil.LocalBaseURL, t.TempDir()))
	validator := connection.NewService(registry, clk, nil)
	replay := NewReplayStore()
	ipLimiter, err := NewIPLimiter(config.ProxyIPNone, clk)
	require.NoError(t, err)
	userLimiter := NewUserLimiter(clk)

	factory := func(ctx context.Context, current connection.Session) (JournalService, error) {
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

	var webPaths []string
	webHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webPaths = append(webPaths, r.Method+" "+r.URL.Path)
		w.Header().Set("X-Web-Delegated", "true")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("web-ok"))
	})

	router := NewRouter(
		Options{BaseURL: "https://myjournal.ink", HTTPS: true, Version: "1.0.0"},
		codec,
		registry,
		factory,
		validator,
		replay,
		NewRefreshTracker(),
		ipLimiter,
		userLimiter,
		clk,
		webHandler,
	)

	// Discovery routes return metadata with security headers, noindex, and HSTS.
	for _, path := range []string{
		"/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/mcp",
		"/.well-known/oauth-authorization-server",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		assert.Equal(t, http.StatusOK, res.Code, path)
		assert.Equal(t, "noindex", res.Header().Get("X-Robots-Tag"), path)
		assert.Equal(t, "max-age=31536000", res.Header().Get("Strict-Transport-Security"), path)
		assert.Equal(t, "nosniff", res.Header().Get("X-Content-Type-Options"), path)
		assert.Equal(t, "no-store", res.Header().Get("Cache-Control"), path)
	}

	// Non-MCP web route delegates to webHandler without injecting noindex.
	webReq := httptest.NewRequest(http.MethodGet, "/help", nil)
	webRes := httptest.NewRecorder()
	router.ServeHTTP(webRes, webReq)
	assert.Equal(t, http.StatusOK, webRes.Code)
	assert.Equal(t, "true", webRes.Header().Get("X-Web-Delegated"))
	assert.Empty(t, webRes.Header().Get("X-Robots-Tag"))

	// /oauth/authorize is IP-rate-limited before delegating to webHandler.
	for range IPBurst {
		authReq := httptest.NewRequest(http.MethodGet, "/oauth/authorize?client_id=abc", nil)
		authReq.RemoteAddr = "198.51.100.50:1234"
		authRes := httptest.NewRecorder()
		router.ServeHTTP(authRes, authReq)
		require.Equal(t, http.StatusOK, authRes.Code)
		assert.Equal(t, "true", authRes.Header().Get("X-Web-Delegated"))
	}
	throttledReq := httptest.NewRequest(http.MethodGet, "/oauth/authorize?client_id=abc", nil)
	throttledReq.RemoteAddr = "198.51.100.50:1235"
	throttledRes := httptest.NewRecorder()
	router.ServeHTTP(throttledRes, throttledReq)
	assert.Equal(t, http.StatusTooManyRequests, throttledRes.Code)
	assert.NotEmpty(t, throttledRes.Header().Get("Retry-After"))
	assert.Empty(t, throttledRes.Header().Get("X-Web-Delegated"))

	// GET /mcp returns 405 Method Not Allowed with Allow: POST.
	mcpGet := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	mcpGetRes := httptest.NewRecorder()
	router.ServeHTTP(mcpGetRes, mcpGet)
	assert.Equal(t, http.StatusMethodNotAllowed, mcpGetRes.Code)
	assert.Equal(t, http.MethodPost, mcpGetRes.Header().Get("Allow"))
	assert.Equal(t, "application/json", mcpGetRes.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", mcpGetRes.Header().Get("Cache-Control"))
	assert.JSONEq(t, `{"error":"method_not_allowed","error_description":"Method not allowed."}`, mcpGetRes.Body.String())

	// Method mismatch on /oauth/* and /.well-known/* returns 405 with populated Allow headers and machine middleware.
	tokenGet := httptest.NewRequest(http.MethodGet, "/oauth/token", nil)
	tokenGetRes := httptest.NewRecorder()
	router.ServeHTTP(tokenGetRes, tokenGet)
	assert.Equal(t, http.StatusMethodNotAllowed, tokenGetRes.Code)
	assert.Equal(t, []string{http.MethodPost}, tokenGetRes.Header().Values("Allow"))
	assert.Equal(t, "application/json", tokenGetRes.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", tokenGetRes.Header().Get("Cache-Control"))
	assert.Equal(t, "noindex", tokenGetRes.Header().Get("X-Robots-Tag"))
	assert.Equal(t, "nosniff", tokenGetRes.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "max-age=31536000", tokenGetRes.Header().Get("Strict-Transport-Security"))
	assert.JSONEq(t, `{"error":"method_not_allowed","error_description":"Method not allowed."}`, tokenGetRes.Body.String())

	metaPost := httptest.NewRequest(http.MethodPost, "/.well-known/oauth-authorization-server", nil)
	metaPostRes := httptest.NewRecorder()
	router.ServeHTTP(metaPostRes, metaPost)
	assert.Equal(t, http.StatusMethodNotAllowed, metaPostRes.Code)
	assert.Contains(t, metaPostRes.Header().Values("Allow"), http.MethodGet)
	assert.Equal(t, "application/json", metaPostRes.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", metaPostRes.Header().Get("Cache-Control"))
	assert.Equal(t, "noindex", metaPostRes.Header().Get("X-Robots-Tag"))
	assert.Equal(t, "nosniff", metaPostRes.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "max-age=31536000", metaPostRes.Header().Get("Strict-Transport-Security"))
	assert.JSONEq(t, `{"error":"method_not_allowed","error_description":"Method not allowed."}`, metaPostRes.Body.String())

	assert.Contains(t, webPaths, "GET /help")
	assert.Contains(t, webPaths, "GET /oauth/authorize")

	// /oauth/register and /oauth/token set security headers once without duplication.
	regReq := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"client_name":"Test","redirect_uris":["https://example.com/cb"]}`))
	regReq.RemoteAddr = "198.51.100.60:1234"
	regRes := httptest.NewRecorder()
	router.ServeHTTP(regRes, regReq)
	require.Equal(t, http.StatusCreated, regRes.Code)
	assert.Equal(t, []string{"nosniff"}, regRes.Header().Values("X-Content-Type-Options"))
	assert.Equal(t, []string{"noindex"}, regRes.Header().Values("X-Robots-Tag"))
	assert.Equal(t, []string{"max-age=31536000"}, regRes.Header().Values("Strict-Transport-Security"))
}

func TestNewRouterPanicRecoveryAndQueryFreeLogs(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	clk := &testutil.StubClock{Time: now}
	codec := session.NewCodec("0123456789abcdef0123456789abcdef")
	registry := connection.NewRegistry(local.New(testutil.LocalBaseURL, t.TempDir()))
	ipLimiter, err := NewIPLimiter(config.ProxyIPNone, clk)
	require.NoError(t, err)

	panickingFactory := func(context.Context, connection.Session) (JournalService, error) {
		panic("sensitive-panic-secret")
	}

	router := NewRouter(
		Options{BaseURL: testutil.LocalBaseURL, HTTPS: false, Version: "1.0.0"},
		codec,
		registry,
		panickingFactory,
		connection.NewService(registry, clk, nil),
		NewReplayStore(),
		NewRefreshTracker(),
		ipLimiter,
		NewUserLimiter(clk),
		clk,
		nil,
	)

	tok, err := codec.EncodeMCPAccessToken(connection.MCPAccessToken{
		Session: connection.Session{
			Connection: connection.Connection{ProviderID: connection.LocalID, AccountID: "dev"},
			IssuedAt:   now,
		},
		ClientID:  "c1",
		Resource:  testutil.LocalBaseURL + "/mcp",
		ExpiresAt: now.Add(time.Hour),
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/mcp?code=secret-query&state=secret-state", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+tok)
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	assert.Equal(t, http.StatusInternalServerError, res.Code)
	assert.Empty(t, res.Header().Get("Strict-Transport-Security"))
	assert.NotContains(t, res.Body.String(), "sensitive-panic-secret")

	var body map[string]string
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &body))
	assert.Equal(t, errCodeServerError, body["error"])
	assert.Equal(t, errDescServerError, body["error_description"])

	logged := logs.String()
	assert.Contains(t, logged, `"msg":"request panic"`)
	assert.Contains(t, logged, `"msg":"request"`)
	assert.Contains(t, logged, `"request_id":`)
	assert.NotContains(t, logged, "sensitive-panic-secret")
	assert.NotContains(t, logged, "secret-query")
	assert.NotContains(t, logged, "secret-state")
}
