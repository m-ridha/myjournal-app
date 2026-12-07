package web

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"myjournal-app/internal/config"
	provider "myjournal-app/internal/core/connection"
	googleProvider "myjournal-app/internal/driven/provider/google"
	localProvider "myjournal-app/internal/driven/provider/local"
	"myjournal-app/internal/driven/session"
	"myjournal-app/internal/driver/web/authsession"
	"myjournal-app/internal/testutil"
)

const (
	testMCPCodeChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	testMCPRedirectURI   = "http://127.0.0.1:43210/callback"
)

func testMCPClientID(t *testing.T, key string, client provider.MCPClient) string {
	t.Helper()
	encoded, err := session.NewCodec(key).EncodeMCPClient(client)
	require.NoError(t, err)
	return encoded
}

func testMCPAuthorizeURL(clientID, redirectURI, state, challenge, resource string) string {
	q := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"code_challenge_method": {"S256"},
		"code_challenge":        {challenge},
		"state":                 {state},
		"resource":              {resource},
	}
	return "/oauth/authorize?" + q.Encode()
}

func TestMCPAuthorizeRejectsInvalidParametersWithoutRedirect(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{BaseURL: "https://myjournal.ink", SessionKey: "0123456789abcdef0123456789abcdef", CookieSecure: true}
	router := newTestRouter(cfg, provider.NewRegistry(localProvider.New(cfg.BaseURL, "")), testutil.StubClock{Time: now}, nil)
	codec := session.NewCodec(cfg.SessionKey)

	validClient := provider.MCPClient{
		ClientName:   "Test Agent",
		RedirectURIs: []string{testMCPRedirectURI},
		IssuedAt:     now,
	}
	validClientID := testMCPClientID(t, cfg.SessionKey, validClient)
	expiredClientID := testMCPClientID(t, cfg.SessionKey, provider.MCPClient{
		ClientName:   "Expired Agent",
		RedirectURIs: []string{testMCPRedirectURI},
		IssuedAt:     now.Add(-provider.MCPClientLifetime),
	})
	wrongPurposeID, err := codec.Encode(provider.Session{
		Connection: provider.Connection{ProviderID: "local", AccountID: "dev"},
		IssuedAt:   now,
	})
	require.NoError(t, err)

	tests := []struct {
		name   string
		target string
	}{
		{name: "missing params", target: "/oauth/authorize"},
		{name: "malformed query", target: "/oauth/authorize?client_id=%zz"},
		{name: "tampered client_id", target: testMCPAuthorizeURL("tampered", testMCPRedirectURI, "s1", testMCPCodeChallenge, "https://myjournal.ink/mcp")},
		{name: "wrong purpose client_id", target: testMCPAuthorizeURL(wrongPurposeID, testMCPRedirectURI, "s1", testMCPCodeChallenge, "https://myjournal.ink/mcp")},
		{name: "expired client_id", target: testMCPAuthorizeURL(expiredClientID, testMCPRedirectURI, "s1", testMCPCodeChallenge, "https://myjournal.ink/mcp")},
		{name: "unregistered redirect_uri", target: testMCPAuthorizeURL(validClientID, "https://evil.example/callback", "s1", testMCPCodeChallenge, "https://myjournal.ink/mcp")},
		{name: "redirect_uri trailing slash mismatch", target: testMCPAuthorizeURL(validClientID, testMCPRedirectURI+"/", "s1", testMCPCodeChallenge, "https://myjournal.ink/mcp")},
		{name: "wrong response_type", target: "/oauth/authorize?" + url.Values{
			"client_id": {validClientID}, "redirect_uri": {testMCPRedirectURI}, "response_type": {"token"},
			"code_challenge_method": {"S256"}, "code_challenge": {testMCPCodeChallenge}, "state": {"s1"}, "resource": {"https://myjournal.ink/mcp"},
		}.Encode()},
		{name: "plain code_challenge_method", target: "/oauth/authorize?" + url.Values{
			"client_id": {validClientID}, "redirect_uri": {testMCPRedirectURI}, "response_type": {"code"},
			"code_challenge_method": {"plain"}, "code_challenge": {testMCPCodeChallenge}, "state": {"s1"}, "resource": {"https://myjournal.ink/mcp"},
		}.Encode()},
		{name: "invalid code_challenge", target: testMCPAuthorizeURL(validClientID, testMCPRedirectURI, "s1", "too-short", "https://myjournal.ink/mcp")},
		{name: "empty state", target: "/oauth/authorize?" + url.Values{
			"client_id": {validClientID}, "redirect_uri": {testMCPRedirectURI}, "response_type": {"code"},
			"code_challenge_method": {"S256"}, "code_challenge": {testMCPCodeChallenge}, "state": {""}, "resource": {"https://myjournal.ink/mcp"},
		}.Encode()},
		{name: "duplicate state", target: testMCPAuthorizeURL(validClientID, testMCPRedirectURI, "s1", testMCPCodeChallenge, "https://myjournal.ink/mcp") + "&state=s2"},
		{name: "wrong resource", target: testMCPAuthorizeURL(validClientID, testMCPRedirectURI, "s1", testMCPCodeChallenge, "https://other.example/mcp")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.target, nil)
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)

			assert.Equal(t, http.StatusBadRequest, res.Code)
			assert.Empty(t, res.Header().Get("Location"))
			assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))
			assert.Equal(t, "noindex", res.Header().Get("X-Robots-Tag"))
			assert.Empty(t, res.Result().Cookies())
			assert.Contains(t, res.Body.String(), "Authorization request could not be verified")
		})
	}
}

func TestMCPAuthorizeUnauthenticatedSignInFlowAndProviderButtons(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "0123456789abcdef0123456789abcdef", CookieSecure: false}
	local := localProvider.New(cfg.BaseURL, "")
	google, err := googleProvider.New(googleProvider.Config{ClientID: "cid", ClientSecret: "csec", BaseURL: cfg.BaseURL})
	require.NoError(t, err)
	router := newTestRouter(cfg, provider.NewRegistry(local, google), testutil.StubClock{Time: now}, nil)

	clientID := testMCPClientID(t, cfg.SessionKey, provider.MCPClient{
		ClientName:   "<script>alert(1)</script>",
		RedirectURIs: []string{testMCPRedirectURI},
		IssuedAt:     now,
	})

	req := httptest.NewRequest(http.MethodGet, testMCPAuthorizeURL(clientID, testMCPRedirectURI, "state-abc", testMCPCodeChallenge, testutil.LocalBaseURL+"/mcp"), nil)
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	require.Equal(t, http.StatusOK, res.Code)
	assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))
	assert.Equal(t, "noindex", res.Header().Get("X-Robots-Tag"))

	body := res.Body.String()
	assert.Contains(t, body, `href="/api/v1/auth/google/login"`)
	assert.Contains(t, body, `href="/api/v1/auth/local/login"`)
	assert.Contains(t, body, "http://127.0.0.1:43210")
	assert.NotContains(t, body, "<script>alert(1)</script>")
	assert.Contains(t, body, "&lt;script&gt;alert(1)&lt;/script&gt;")

	cookies := res.Result().Cookies()
	require.Len(t, cookies, 1)
	authCookie := cookies[0]
	assert.Equal(t, authsession.MCPAuthCookieName, authCookie.Name)
	assert.Equal(t, "/", authCookie.Path)
	assert.True(t, authCookie.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, authCookie.SameSite)
	assert.Equal(t, int(provider.LoginLifetime.Seconds()), authCookie.MaxAge)

	// Simulate completing local login while carrying mj_mcp_auth.
	cbReq := httptest.NewRequest(http.MethodGet, localProvider.CallbackPath, nil)
	cbReq.AddCookie(authCookie)
	cbRes := httptest.NewRecorder()
	router.ServeHTTP(cbRes, cbReq)

	require.Equal(t, http.StatusFound, cbRes.Code)
	assert.Equal(t, "/oauth/authorize", cbRes.Header().Get("Location"))

	var sessionCookie *http.Cookie
	for _, c := range cbRes.Result().Cookies() {
		if c.Name == authsession.CookieName {
			sessionCookie = c
		}
		assert.NotEqual(t, authsession.MCPAuthCookieName, c.Name, "valid mj_mcp_auth must survive login redirect")
	}
	require.NotNil(t, sessionCookie)

	// Resume /oauth/authorize without query params once signed in.
	resumeReq := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
	resumeReq.AddCookie(authCookie)
	resumeReq.AddCookie(sessionCookie)
	resumeRes := httptest.NewRecorder()
	router.ServeHTTP(resumeRes, resumeReq)

	require.Equal(t, http.StatusOK, resumeRes.Code)
	assert.Equal(t, "no-store", resumeRes.Header().Get("Cache-Control"))
	assert.Equal(t, "noindex", resumeRes.Header().Get("X-Robots-Tag"))
	assert.Contains(t, resumeRes.Header().Get("Content-Security-Policy"), "form-action 'self' http://127.0.0.1:43210")

	resumeBody := resumeRes.Body.String()
	assert.Contains(t, resumeBody, "dev@localhost")
	assert.Contains(t, resumeBody, "http://127.0.0.1:43210")
	assert.Contains(t, resumeBody, testutil.LocalBaseURL+"/mcp")
	assert.Contains(t, resumeBody, "Disconnect")
	assert.Contains(t, resumeBody, "Sign out")
}

func TestMCPAuthorizeApproveAndDenyFlows(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{BaseURL: "https://myjournal.ink", SessionKey: "0123456789abcdef0123456789abcdef", CookieSecure: true}
	router := newTestRouter(cfg, provider.NewRegistry(localProvider.New(cfg.BaseURL, "")), testutil.StubClock{Time: now}, nil)
	codec := session.NewCodec(cfg.SessionKey)

	redirectWithQuery := "https://claude.ai/api/mcp/auth_callback?flow=1"
	clientID := testMCPClientID(t, cfg.SessionKey, provider.MCPClient{
		ClientName:   "",
		RedirectURIs: []string{redirectWithQuery},
		IssuedAt:     now,
	})

	getReq := httptest.NewRequest(http.MethodGet, testMCPAuthorizeURL(clientID, redirectWithQuery, "state-xyz", testMCPCodeChallenge, "https://myjournal.ink/mcp"), nil)
	addLocalSessionCookie(t, getReq, cfg.SessionKey, now)
	getRes := httptest.NewRecorder()
	router.ServeHTTP(getRes, getReq)
	require.Equal(t, http.StatusOK, getRes.Code)
	assert.Contains(t, getRes.Body.String(), "External MCP client")
	assert.Contains(t, getRes.Body.String(), "https://claude.ai")
	assert.NotContains(t, getRes.Body.String(), "flow=1")

	var mcpCookie *http.Cookie
	for _, c := range getRes.Result().Cookies() {
		if c.Name == authsession.MCPAuthCookieName {
			mcpCookie = c
		}
	}
	require.NotNil(t, mcpCookie)
	txNonce := extractMCPFormTx(t, getRes.Body.String())

	postForm := url.Values{"action": {"approve"}, "tx": {txNonce}}.Encode()

	t.Run("cross-origin post rejected", func(t *testing.T) {
		postReq := httptest.NewRequest(http.MethodPost, "https://myjournal.ink/oauth/authorize", strings.NewReader(postForm))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.Header.Set("Origin", "https://attacker.example")
		postReq.AddCookie(mcpCookie)
		addLocalSessionCookie(t, postReq, cfg.SessionKey, now)
		postRes := httptest.NewRecorder()
		router.ServeHTTP(postRes, postReq)
		assert.Equal(t, http.StatusForbidden, postRes.Code)
	})

	t.Run("approve mints single-use code and clears pending cookie", func(t *testing.T) {
		postReq := httptest.NewRequest(http.MethodPost, "https://myjournal.ink/oauth/authorize", strings.NewReader(postForm))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.Header.Set("Origin", "https://myjournal.ink")
		postReq.AddCookie(mcpCookie)
		addLocalSessionCookie(t, postReq, cfg.SessionKey, now)
		postRes := httptest.NewRecorder()
		router.ServeHTTP(postRes, postReq)

		require.Equal(t, http.StatusFound, postRes.Code)
		loc := postRes.Header().Get("Location")
		parsed, err := url.Parse(loc)
		require.NoError(t, err)
		assert.Equal(t, "https", parsed.Scheme)
		assert.Equal(t, "claude.ai", parsed.Host)
		assert.Equal(t, "/api/mcp/auth_callback", parsed.Path)
		assert.Equal(t, "1", parsed.Query().Get("flow"))
		assert.Equal(t, "state-xyz", parsed.Query().Get("state"))

		rawCode := parsed.Query().Get("code")
		require.NotEmpty(t, rawCode)
		authCode, err := codec.DecodeMCPAuthCode(rawCode)
		require.NoError(t, err)
		jtiBytes, err := base64.RawURLEncoding.DecodeString(authCode.ID)
		require.NoError(t, err)
		assert.Len(t, jtiBytes, 16)
		assert.Equal(t, "dev", authCode.Session.AccountID)
		assert.Equal(t, clientID, authCode.ClientID)
		assert.Equal(t, redirectWithQuery, authCode.RedirectURI)
		assert.Equal(t, testMCPCodeChallenge, authCode.CodeChallenge)
		assert.Equal(t, "https://myjournal.ink/mcp", authCode.Resource)
		assert.True(t, authCode.ExpiresAt.Equal(now.Add(provider.MCPAuthCodeLifetime)))

		cookies := postRes.Result().Cookies()
		require.Len(t, cookies, 1)
		assert.Equal(t, authsession.MCPAuthCookieName, cookies[0].Name)
		assert.Equal(t, -1, cookies[0].MaxAge)
		assert.Empty(t, cookies[0].Value)
		assert.True(t, cookies[0].Secure)
	})

	t.Run("deny redirects with access_denied and clears pending cookie", func(t *testing.T) {
		denyForm := url.Values{"action": {"deny"}, "tx": {txNonce}}.Encode()
		postReq := httptest.NewRequest(http.MethodPost, "https://myjournal.ink/oauth/authorize", strings.NewReader(denyForm))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.Header.Set("Origin", "https://myjournal.ink")
		postReq.AddCookie(mcpCookie)
		addLocalSessionCookie(t, postReq, cfg.SessionKey, now)
		postRes := httptest.NewRecorder()
		router.ServeHTTP(postRes, postReq)

		require.Equal(t, http.StatusFound, postRes.Code)
		parsed, err := url.Parse(postRes.Header().Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, "access_denied", parsed.Query().Get("error"))
		assert.Equal(t, "state-xyz", parsed.Query().Get("state"))
		assert.Empty(t, parsed.Query().Get("code"))

		cookies := postRes.Result().Cookies()
		require.Len(t, cookies, 1)
		assert.Equal(t, authsession.MCPAuthCookieName, cookies[0].Name)
		assert.Equal(t, -1, cookies[0].MaxAge)
	})

	t.Run("approve without valid session fails closed", func(t *testing.T) {
		postReq := httptest.NewRequest(http.MethodPost, "https://myjournal.ink/oauth/authorize", strings.NewReader(postForm))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.Header.Set("Origin", "https://myjournal.ink")
		postReq.AddCookie(mcpCookie)
		postRes := httptest.NewRecorder()
		router.ServeHTTP(postRes, postReq)

		assert.Equal(t, http.StatusUnauthorized, postRes.Code)
		assert.Empty(t, postRes.Header().Get("Location"))
	})

	t.Run("stale tx rejected without clearing newer transaction", func(t *testing.T) {
		get2Req := httptest.NewRequest(http.MethodGet, testMCPAuthorizeURL(clientID, redirectWithQuery, "state-newer", testMCPCodeChallenge, "https://myjournal.ink/mcp"), nil)
		addLocalSessionCookie(t, get2Req, cfg.SessionKey, now)
		get2Res := httptest.NewRecorder()
		router.ServeHTTP(get2Res, get2Req)
		require.Equal(t, http.StatusOK, get2Res.Code)

		var newerCookie *http.Cookie
		for _, c := range get2Res.Result().Cookies() {
			if c.Name == authsession.MCPAuthCookieName {
				newerCookie = c
			}
		}
		require.NotNil(t, newerCookie)
		newerNonce := extractMCPFormTx(t, get2Res.Body.String())
		require.NotEqual(t, txNonce, newerNonce)

		stalePost := httptest.NewRequest(http.MethodPost, "https://myjournal.ink/oauth/authorize", strings.NewReader(url.Values{"action": {"approve"}, "tx": {txNonce}}.Encode()))
		stalePost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		stalePost.Header.Set("Origin", "https://myjournal.ink")
		stalePost.AddCookie(newerCookie)
		addLocalSessionCookie(t, stalePost, cfg.SessionKey, now)
		staleRes := httptest.NewRecorder()
		router.ServeHTTP(staleRes, stalePost)
		assert.Equal(t, http.StatusBadRequest, staleRes.Code)
		assert.Empty(t, staleRes.Header().Get("Location"))
		for _, c := range staleRes.Result().Cookies() {
			assert.NotEqual(t, authsession.MCPAuthCookieName, c.Name, "stale tx post must not clear newer pending cookie")
		}

		// Newer form submission still succeeds with the intact pending cookie.
		newerPost := httptest.NewRequest(http.MethodPost, "https://myjournal.ink/oauth/authorize", strings.NewReader(url.Values{"action": {"approve"}, "tx": {newerNonce}}.Encode()))
		newerPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		newerPost.Header.Set("Origin", "https://myjournal.ink")
		newerPost.AddCookie(newerCookie)
		addLocalSessionCookie(t, newerPost, cfg.SessionKey, now)
		newerRes := httptest.NewRecorder()
		router.ServeHTTP(newerRes, newerPost)
		require.Equal(t, http.StatusFound, newerRes.Code)
		parsed, err := url.Parse(newerRes.Header().Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, "state-newer", parsed.Query().Get("state"))
	})

	t.Run("max-size client fits pending authorize cookie", func(t *testing.T) {
		longOrigin := "https://" + strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + "." + strings.Repeat("d", 60) + ".com"
		longCfg := config.Config{BaseURL: longOrigin, SessionKey: cfg.SessionKey, CookieSecure: true}
		longRouter := newTestRouter(longCfg, provider.NewRegistry(localProvider.New(longCfg.BaseURL, "")), testutil.StubClock{Time: now}, nil)

		longRedirect := "https://claude.ai/" + strings.Repeat("r", provider.MaxMCPRedirectURIBytes-len("https://claude.ai/"))
		extraRedirect := "https://example.com/" + strings.Repeat("q", 96)
		maxClientID := testMCPClientID(t, cfg.SessionKey, provider.MCPClient{
			ClientName:   strings.Repeat("n", provider.MaxMCPClientNameBytes),
			RedirectURIs: []string{longRedirect, extraRedirect},
			IssuedAt:     now,
		})
		require.LessOrEqual(t, len(maxClientID), provider.MaxMCPClientIDBytes)
		require.Greater(t, len(maxClientID), 950)

		for _, state := range []string{
			strings.Repeat("s", maxMCPStateBytes),
			strings.Repeat("&", maxMCPStateBytes),
			strings.Repeat("\"", maxMCPStateBytes),
			strings.Repeat("\u2028", maxMCPStateBytes/3),
		} {
			maxGet := httptest.NewRequest(http.MethodGet, testMCPAuthorizeURL(maxClientID, longRedirect, state, testMCPCodeChallenge, longOrigin+"/mcp"), nil)
			addLocalSessionCookie(t, maxGet, cfg.SessionKey, now)
			maxRes := httptest.NewRecorder()
			longRouter.ServeHTTP(maxRes, maxGet)
			require.Equal(t, http.StatusOK, maxRes.Code)

			var hasMCPCookie bool
			for _, c := range maxRes.Result().Cookies() {
				if c.Name == authsession.MCPAuthCookieName && len(c.Value) > 0 {
					hasMCPCookie = true
				}
			}
			assert.True(t, hasMCPCookie)
		}
	})

	t.Run("post without pending cookie fails without redirect", func(t *testing.T) {
		postReq := httptest.NewRequest(http.MethodPost, "https://myjournal.ink/oauth/authorize", strings.NewReader(postForm))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postReq.Header.Set("Origin", "https://myjournal.ink")
		addLocalSessionCookie(t, postReq, cfg.SessionKey, now)
		postRes := httptest.NewRecorder()
		router.ServeHTTP(postRes, postReq)

		assert.Equal(t, http.StatusBadRequest, postRes.Code)
		assert.Empty(t, postRes.Header().Get("Location"))
	})
}

func TestMCPAuthorizeAccountSwitchRequiresFreshConsent(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{BaseURL: "https://myjournal.ink", SessionKey: "0123456789abcdef0123456789abcdef", CookieSecure: true}
	googleProv, err := googleProvider.New(googleProvider.Config{ClientID: "cid", ClientSecret: "csec", BaseURL: cfg.BaseURL})
	require.NoError(t, err)
	router := newTestRouter(cfg, provider.NewRegistry(localProvider.New(cfg.BaseURL, ""), googleProv), testutil.StubClock{Time: now}, nil)
	codec := session.NewCodec(cfg.SessionKey)

	clientID := testMCPClientID(t, cfg.SessionKey, provider.MCPClient{
		ClientName:   "Switch Agent",
		RedirectURIs: []string{testMCPRedirectURI},
		IssuedAt:     now,
	})

	getReq := httptest.NewRequest(http.MethodGet, testMCPAuthorizeURL(clientID, testMCPRedirectURI, "state-switch", testMCPCodeChallenge, "https://myjournal.ink/mcp"), nil)
	addLocalSessionCookie(t, getReq, cfg.SessionKey, now)
	getRes := httptest.NewRecorder()
	router.ServeHTTP(getRes, getReq)
	require.Equal(t, http.StatusOK, getRes.Code)

	var cookieA *http.Cookie
	for _, c := range getRes.Result().Cookies() {
		if c.Name == authsession.MCPAuthCookieName {
			cookieA = c
		}
	}
	require.NotNil(t, cookieA)
	nonceA := extractMCPFormTx(t, getRes.Body.String())

	// User switches session to a different account in another tab.
	googleSessionVal, err := codec.Encode(provider.Session{
		Connection: provider.Connection{
			ProviderID:   provider.GoogleID,
			AccountID:    "google-sub-b",
			AccountEmail: "other@example.com",
			Credentials:  "tok-b",
		},
		IssuedAt: now,
	})
	require.NoError(t, err)
	sessionCookieB := authsession.Cookie(googleSessionVal, now.Add(provider.Lifetime), true)

	// Submitting the stale consent page under the new account fails with 400 and no code redirect.
	staleApprove := httptest.NewRequest(http.MethodPost, "https://myjournal.ink/oauth/authorize", strings.NewReader(url.Values{"action": {"approve"}, "tx": {nonceA}}.Encode()))
	staleApprove.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	staleApprove.Header.Set("Origin", "https://myjournal.ink")
	staleApprove.AddCookie(cookieA)
	staleApprove.AddCookie(sessionCookieB)
	staleRes := httptest.NewRecorder()
	router.ServeHTTP(staleRes, staleApprove)
	assert.Equal(t, http.StatusBadRequest, staleRes.Code)
	assert.Empty(t, staleRes.Header().Get("Location"))

	// Resuming GET /oauth/authorize re-renders consent for account B with a rotated nonce.
	refreshGet := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
	refreshGet.AddCookie(cookieA)
	refreshGet.AddCookie(sessionCookieB)
	refreshRes := httptest.NewRecorder()
	router.ServeHTTP(refreshRes, refreshGet)
	require.Equal(t, http.StatusOK, refreshRes.Code)
	assert.Contains(t, refreshRes.Body.String(), "other@example.com")

	var cookieB *http.Cookie
	for _, c := range refreshRes.Result().Cookies() {
		if c.Name == authsession.MCPAuthCookieName {
			cookieB = c
		}
	}
	require.NotNil(t, cookieB)
	nonceB := extractMCPFormTx(t, refreshRes.Body.String())
	assert.NotEqual(t, nonceA, nonceB)

	// Submitting the fresh consent form under account B issues a code bound to google-sub-b.
	freshApprove := httptest.NewRequest(http.MethodPost, "https://myjournal.ink/oauth/authorize", strings.NewReader(url.Values{"action": {"approve"}, "tx": {nonceB}}.Encode()))
	freshApprove.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	freshApprove.Header.Set("Origin", "https://myjournal.ink")
	freshApprove.AddCookie(cookieB)
	freshApprove.AddCookie(sessionCookieB)
	freshRes := httptest.NewRecorder()
	router.ServeHTTP(freshRes, freshApprove)
	require.Equal(t, http.StatusFound, freshRes.Code)

	loc, err := url.Parse(freshRes.Header().Get("Location"))
	require.NoError(t, err)
	code, err := codec.DecodeMCPAuthCode(loc.Query().Get("code"))
	require.NoError(t, err)
	assert.Equal(t, provider.GoogleID, code.Session.ProviderID)
	assert.Equal(t, "google-sub-b", code.Session.AccountID)
}

func TestMCPAuthorizeLocalizationAndLanguageReturn(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "0123456789abcdef0123456789abcdef"}
	router := newTestRouter(cfg, provider.NewRegistry(localProvider.New(cfg.BaseURL, "")), testutil.StubClock{Time: now}, nil)
	clientID := testMCPClientID(t, cfg.SessionKey, provider.MCPClient{
		ClientName:   "Codex",
		RedirectURIs: []string{testMCPRedirectURI},
		IssuedAt:     now,
	})

	langReq := httptest.NewRequest(http.MethodPost, "/settings/language", strings.NewReader(url.Values{"language": {"id"}, "return_to": {"/oauth/authorize"}}.Encode()))
	langReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	langRes := httptest.NewRecorder()
	router.ServeHTTP(langRes, langReq)
	require.Equal(t, http.StatusSeeOther, langRes.Code)
	assert.Equal(t, "/oauth/authorize", langRes.Header().Get("Location"))

	req := httptest.NewRequest(http.MethodGet, testMCPAuthorizeURL(clientID, testMCPRedirectURI, "s1", testMCPCodeChallenge, testutil.LocalBaseURL+"/mcp"), nil)
	req.AddCookie(&http.Cookie{Name: languageCookieName, Value: "id"})
	addLocalSessionCookie(t, req, cfg.SessionKey, now)
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code)
	body := res.Body.String()
	assert.Contains(t, body, `<html lang="id"`)
	assert.Contains(t, body, "Izinkan akses agen AI")
	assert.Contains(t, body, "Putuskan koneksi")
	assert.Contains(t, body, "Keluar")
}

func TestPublicPagesDiscloseMCPAccessInBothLanguages(t *testing.T) {
	cfg := config.Config{BaseURL: "https://myjournal.ink", SessionKey: "0123456789abcdef0123456789abcdef", CookieSecure: true}
	router := newTestRouter(cfg, provider.NewRegistry(), testutil.StubClock{Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}, nil)

	for _, tc := range []struct {
		path  string
		terms []string
	}{
		{"/en/help", []string{"https://myjournal.ink/mcp", "OAuth 2.1", "Disconnect", "Signing out"}},
		{"/id/help", []string{"https://myjournal.ink/mcp", "OAuth 2.1", "Putuskan koneksi", "Keluar"}},
		{"/en/privacy", []string{"https://myjournal.ink/mcp", "Google Drive Trash", "Disconnect", "Signing out"}},
		{"/id/privacy", []string{"https://myjournal.ink/mcp", "Sampah Google Drive", "Putuskan koneksi", "Keluar"}},
		{"/en/terms", []string{"https://myjournal.ink/mcp", "Google Drive Trash", "Disconnect", "Signing out"}},
		{"/id/terms", []string{"https://myjournal.ink/mcp", "Sampah Google Drive", "Putuskan koneksi", "Keluar"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			res := httptest.NewRecorder()
			router.ServeHTTP(res, httptest.NewRequest(http.MethodGet, tc.path, nil))
			require.Equal(t, http.StatusOK, res.Code)
			body := res.Body.String()
			for _, term := range tc.terms {
				assert.Contains(t, body, term)
			}
		})
	}
}

var txInputPattern = regexp.MustCompile(`<input type="hidden" name="tx" value="([^"]+)">`)

func extractMCPFormTx(t *testing.T, body string) string {
	t.Helper()
	match := txInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)
	return match[1]
}
