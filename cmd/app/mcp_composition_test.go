package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"myjournal-app/internal/config"
	"myjournal-app/internal/testutil"
)

func TestMCPAppCompositionEndToEnd(t *testing.T) {
	cfg := config.Config{
		BaseURL:       testutil.LocalBaseURL,
		Port:          3030,
		LogLevel:      "info",
		SessionKey:    "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		CookieSecure:  false,
		Providers:     "local",
		LocalDataDir:  t.TempDir(),
		ProxyIPSource: config.ProxyIPNone,
	}

	app, cleanup, err := BuildApp(cfg)
	require.NoError(t, err)
	t.Cleanup(cleanup)

	handler := app.Server.Handler

	// 1. Metadata discovery derives strictly from configured APP_BASE_URL.
	for _, path := range []string{
		"/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/mcp",
		"/.well-known/oauth-authorization-server",
	} {
		req := httptest.NewRequest(http.MethodGet, testutil.LocalBaseURL+path, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		assert.Equal(t, http.StatusOK, res.Code, path)
	}

	// 2. Dynamic Client Registration returns a sealed client_id.
	regBody := `{"client_name":"Composition Agent","redirect_uris":["http://127.0.0.1:49999/cb"],"token_endpoint_auth_method":"none"}`
	regReq := httptest.NewRequest(http.MethodPost, testutil.LocalBaseURL+"/oauth/register", strings.NewReader(regBody))
	regReq.RemoteAddr = "127.0.0.1:50001"
	regReq.Header.Set("Content-Type", "application/json")
	regRes := httptest.NewRecorder()
	handler.ServeHTTP(regRes, regReq)
	require.Equal(t, http.StatusCreated, regRes.Code)

	var regResp struct {
		ClientID string `json:"client_id"`
	}
	require.NoError(t, json.Unmarshal(regRes.Body.Bytes(), &regResp))
	require.NotEmpty(t, regResp.ClientID)

	// 3. Generate PKCE challenge and start GET /oauth/authorize while signed out.
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authParams := url.Values{
		"client_id":             {regResp.ClientID},
		"redirect_uri":          {"http://127.0.0.1:49999/cb"},
		"response_type":         {"code"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"state-xyz"},
		"resource":              {testutil.LocalBaseURL + "/mcp"},
	}
	authURL := testutil.LocalBaseURL + "/oauth/authorize?" + authParams.Encode()

	unauthReq := httptest.NewRequest(http.MethodGet, authURL, nil)
	unauthReq.RemoteAddr = "127.0.0.1:50002"
	unauthRes := httptest.NewRecorder()
	handler.ServeHTTP(unauthRes, unauthReq)
	require.Equal(t, http.StatusOK, unauthRes.Code)
	assert.Contains(t, unauthRes.Body.String(), "/api/v1/auth/local/login")
	cookies := unauthRes.Result().Cookies()
	require.NotEmpty(t, findCookie(cookies, "mj_mcp_auth"))

	// 4. Local provider login completes and redirects back to /oauth/authorize when mj_mcp_auth is present.
	loginReq := httptest.NewRequest(http.MethodGet, testutil.LocalBaseURL+"/api/v1/auth/local/login", nil)
	for _, c := range cookies {
		loginReq.AddCookie(c)
	}
	loginRes := httptest.NewRecorder()
	handler.ServeHTTP(loginRes, loginReq)
	require.Equal(t, http.StatusFound, loginRes.Code)

	cbReq := httptest.NewRequest(http.MethodGet, loginRes.Header().Get("Location"), nil)
	for _, c := range cookies {
		cbReq.AddCookie(c)
	}
	cbRes := httptest.NewRecorder()
	handler.ServeHTTP(cbRes, cbReq)
	require.Equal(t, http.StatusFound, cbRes.Code)
	assert.Equal(t, "/oauth/authorize", cbRes.Header().Get("Location"))

	sessionCookie := findCookie(cbRes.Result().Cookies(), "mj_session")
	require.NotNil(t, sessionCookie)

	// Browser session cookie cannot be used as an MCP Bearer token.
	cookieAsBearer := callMCPRequest(t, handler, sessionCookie.Value, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	assert.Equal(t, http.StatusUnauthorized, cookieAsBearer.Code)

	// 5. GET /oauth/authorize while signed in renders localized consent form.
	consentGetReq := httptest.NewRequest(http.MethodGet, testutil.LocalBaseURL+"/oauth/authorize", nil)
	consentGetReq.RemoteAddr = "127.0.0.1:50003"
	for _, c := range mergeCookies(cookies, cbRes.Result().Cookies()) {
		consentGetReq.AddCookie(c)
	}
	consentGetRes := httptest.NewRecorder()
	handler.ServeHTTP(consentGetRes, consentGetReq)
	require.Equal(t, http.StatusOK, consentGetRes.Code)
	assert.Contains(t, consentGetRes.Body.String(), "Composition Agent")
	assert.Contains(t, consentGetRes.Body.String(), `action="/oauth/authorize"`)
	txMatch := regexp.MustCompile(`<input type="hidden" name="tx" value="([^"]+)">`).FindStringSubmatch(consentGetRes.Body.String())
	require.Len(t, txMatch, 2)

	// 6. POST /oauth/authorize approve issues single-use 60s code to redirect_uri.
	approveForm := url.Values{"action": {"approve"}, "tx": {txMatch[1]}}.Encode()
	approveReq := httptest.NewRequest(http.MethodPost, testutil.LocalBaseURL+"/oauth/authorize", strings.NewReader(approveForm))
	approveReq.RemoteAddr = "127.0.0.1:50004"
	approveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	approveReq.Header.Set("Origin", testutil.LocalBaseURL)
	for _, c := range mergeCookies(cookies, cbRes.Result().Cookies(), consentGetRes.Result().Cookies()) {
		approveReq.AddCookie(c)
	}
	approveRes := httptest.NewRecorder()
	handler.ServeHTTP(approveRes, approveReq)
	require.Equal(t, http.StatusFound, approveRes.Code)

	redirected, err := url.Parse(approveRes.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "state-xyz", redirected.Query().Get("state"))
	authCode := redirected.Query().Get("code")
	require.NotEmpty(t, authCode)

	// 7. Exchange code with PKCE at POST /oauth/token.
	tokenForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {authCode},
		"redirect_uri":  {"http://127.0.0.1:49999/cb"},
		"client_id":     {regResp.ClientID},
		"code_verifier": {verifier},
		"resource":      {testutil.LocalBaseURL + "/mcp"},
	}
	tokenReq := httptest.NewRequest(http.MethodPost, testutil.LocalBaseURL+"/oauth/token", strings.NewReader(tokenForm.Encode()))
	tokenReq.RemoteAddr = "127.0.0.1:50005"
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenRes := httptest.NewRecorder()
	handler.ServeHTTP(tokenRes, tokenReq)
	require.Equal(t, http.StatusOK, tokenRes.Code)
	assert.Equal(t, "no-store", tokenRes.Header().Get("Cache-Control"))

	var tokenPair struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	require.NoError(t, json.Unmarshal(tokenRes.Body.Bytes(), &tokenPair))
	require.NotEmpty(t, tokenPair.AccessToken)
	require.NotEmpty(t, tokenPair.RefreshToken)
	assert.Positive(t, tokenPair.ExpiresIn)

	// Replaying the same authorization code fails cleanly.
	replayReq := httptest.NewRequest(http.MethodPost, testutil.LocalBaseURL+"/oauth/token", strings.NewReader(tokenForm.Encode()))
	replayReq.RemoteAddr = "127.0.0.1:50006"
	replayReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	replayRes := httptest.NewRecorder()
	handler.ServeHTTP(replayRes, replayReq)
	assert.Equal(t, http.StatusBadRequest, replayRes.Code)

	// Refresh token exchanges for a fresh access token.
	refreshForm := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tokenPair.RefreshToken},
		"client_id":     {regResp.ClientID},
		"resource":      {testutil.LocalBaseURL + "/mcp"},
	}
	refreshReq := httptest.NewRequest(http.MethodPost, testutil.LocalBaseURL+"/oauth/token", strings.NewReader(refreshForm.Encode()))
	refreshReq.RemoteAddr = "127.0.0.1:50007"
	refreshReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	refreshRes := httptest.NewRecorder()
	handler.ServeHTTP(refreshRes, refreshReq)
	require.Equal(t, http.StatusOK, refreshRes.Code)

	var rotatedPair struct {
		RefreshToken string `json:"refresh_token"`
	}
	require.NoError(t, json.Unmarshal(refreshRes.Body.Bytes(), &rotatedPair))
	require.NotEmpty(t, rotatedPair.RefreshToken)

	// Replaying the prior refresh token fails with 400 and revokes the token family.
	replayedRefreshReq := httptest.NewRequest(http.MethodPost, testutil.LocalBaseURL+"/oauth/token", strings.NewReader(refreshForm.Encode()))
	replayedRefreshReq.RemoteAddr = "127.0.0.1:50008"
	replayedRefreshReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	replayedRefreshRes := httptest.NewRecorder()
	handler.ServeHTTP(replayedRefreshRes, replayedRefreshReq)
	assert.Equal(t, http.StatusBadRequest, replayedRefreshRes.Code)

	revokedFamilyForm := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rotatedPair.RefreshToken},
		"client_id":     {regResp.ClientID},
		"resource":      {testutil.LocalBaseURL + "/mcp"},
	}
	revokedFamilyReq := httptest.NewRequest(http.MethodPost, testutil.LocalBaseURL+"/oauth/token", strings.NewReader(revokedFamilyForm.Encode()))
	revokedFamilyReq.RemoteAddr = "127.0.0.1:50009"
	revokedFamilyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	revokedFamilyRes := httptest.NewRecorder()
	handler.ServeHTTP(revokedFamilyRes, revokedFamilyReq)
	assert.Equal(t, http.StatusBadRequest, revokedFamilyRes.Code)

	// 8. MCP Bearer token is rejected if supplied as a web session cookie.
	webWithBearerCookie := httptest.NewRequest(http.MethodGet, testutil.LocalBaseURL+"/api/v1/entries", nil)
	webWithBearerCookie.AddCookie(&http.Cookie{Name: "mj_session", Value: tokenPair.AccessToken})
	webCookieRes := httptest.NewRecorder()
	handler.ServeHTTP(webCookieRes, webWithBearerCookie)
	assert.Equal(t, http.StatusUnauthorized, webCookieRes.Code)

	// 9. GET /mcp returns 405, untrusted Origin returns 403, RequestAuthority blocks unexpected Host.
	getMCP := httptest.NewRequest(http.MethodGet, testutil.LocalBaseURL+"/mcp", nil)
	getMCP.Header.Set("Authorization", "Bearer "+tokenPair.AccessToken)
	getMCPRes := httptest.NewRecorder()
	handler.ServeHTTP(getMCPRes, getMCP)
	assert.Equal(t, http.StatusMethodNotAllowed, getMCPRes.Code)

	badOrigin := callMCPRequest(t, handler, tokenPair.AccessToken, "https://evil.example", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	assert.Equal(t, http.StatusForbidden, badOrigin.Code)

	badHost := httptest.NewRequest(http.MethodPost, testutil.LocalBaseURL+"/mcp", strings.NewReader(`{}`))
	badHost.Host = "evil.example:3030"
	badHostRes := httptest.NewRecorder()
	handler.ServeHTTP(badHostRes, badHost)
	assert.Equal(t, http.StatusForbidden, badHostRes.Code)

	// 10. Full MCP JSON-RPC flow: initialize, tools/list, save_entry (no base_version), get_entry, list_entries, get_calendar, delete_entry.
	initRes := callMCPRequest(t, handler, tokenPair.AccessToken, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"comp","version":"1.0"}}}`)
	require.Equal(t, http.StatusOK, initRes.Code)

	listToolsRes := callMCPRequest(t, handler, tokenPair.AccessToken, "", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	require.Equal(t, http.StatusOK, listToolsRes.Code)
	assert.Contains(t, listToolsRes.Body.String(), "list_entries")
	assert.Contains(t, listToolsRes.Body.String(), "save_entry")
	assert.Contains(t, listToolsRes.Body.String(), "delete_entry")

	saveRes := callMCPRequest(t, handler, tokenPair.AccessToken, "", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"save_entry","arguments":{"date":"2025-12-01","text":"First MCP line"}}}`)
	require.Equal(t, http.StatusOK, saveRes.Code)
	assert.Contains(t, saveRes.Body.String(), "First MCP line")

	saveOverwriteRes := callMCPRequest(t, handler, tokenPair.AccessToken, "", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"save_entry","arguments":{"date":"2025-12-01","text":"Updated without base_version"}}}`)
	require.Equal(t, http.StatusOK, saveOverwriteRes.Code)
	assert.Contains(t, saveOverwriteRes.Body.String(), "Updated without base_version")

	getRes := callMCPRequest(t, handler, tokenPair.AccessToken, "", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"get_entry","arguments":{"date":"2025-12-01","fresh":true}}}`)
	require.Equal(t, http.StatusOK, getRes.Code)
	assert.Contains(t, getRes.Body.String(), "Updated without base_version")

	listEntriesRes := callMCPRequest(t, handler, tokenPair.AccessToken, "", `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"list_entries","arguments":{"page":1,"size":5}}}`)
	require.Equal(t, http.StatusOK, listEntriesRes.Code)
	assert.Contains(t, listEntriesRes.Body.String(), "2025-12-01")

	calRes := callMCPRequest(t, handler, tokenPair.AccessToken, "", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"get_calendar","arguments":{"month":"2025-12"}}}`)
	require.Equal(t, http.StatusOK, calRes.Code)
	assert.Contains(t, calRes.Body.String(), "2025-12-01")

	delRes := callMCPRequest(t, handler, tokenPair.AccessToken, "", `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"delete_entry","arguments":{"date":"2025-12-01"}}}`)
	require.Equal(t, http.StatusOK, delRes.Code)

	// 11. Exceeding per-user burst triggers HTTP 429 + Retry-After within the 12-request burst ceiling.
	var sawRateLimit bool
	var rateLimitAttempt int
	for i := 1; i <= 13; i++ {
		rlRes := callMCPRequest(t, handler, tokenPair.AccessToken, "", `{"jsonrpc":"2.0","id":9,"method":"ping"}`)
		if rlRes.Code == http.StatusTooManyRequests {
			sawRateLimit = true
			rateLimitAttempt = i
			assert.NotEmpty(t, rlRes.Header().Get("Retry-After"))
			break
		}
	}
	assert.True(t, sawRateLimit)
	assert.LessOrEqual(t, rateLimitAttempt, 13)
}

func callMCPRequest(t *testing.T, handler http.Handler, bearer, origin, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, testutil.LocalBaseURL+"/mcp", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name && c.Value != "" {
			return c
		}
	}
	return nil
}

func mergeCookies(groups ...[]*http.Cookie) []*http.Cookie {
	byName := make(map[string]*http.Cookie)
	order := make([]string, 0)
	for _, group := range groups {
		for _, c := range group {
			if c.Value == "" || c.MaxAge < 0 {
				delete(byName, c.Name)
				continue
			}
			if _, exists := byName[c.Name]; !exists {
				order = append(order, c.Name)
			}
			byName[c.Name] = c
		}
	}
	out := make([]*http.Cookie, 0, len(byName))
	for _, name := range order {
		if c, ok := byName[name]; ok {
			out = append(out, c)
		}
	}
	return out
}
