package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"myjournal-app/internal/core/connection"
	"myjournal-app/internal/driven/provider/google"
	"myjournal-app/internal/driven/provider/local"
	"myjournal-app/internal/driven/session"
	"myjournal-app/internal/testutil"
)

func TestOAuthMetadataDerivedStrictlyFromBaseURL(t *testing.T) {
	clk := &testutil.StubClock{Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	codec := session.NewCodec("0123456789abcdef0123456789abcdef")
	h := NewOAuthHandler("https://myjournal.ink/", codec, NewReplayStore(), NewRefreshTracker(), nil, clk)

	t.Run("protected resource metadata", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil)
		req.Host = "evil.example"
		req.Header.Set("X-Forwarded-Host", "attacker.example")
		req.Header.Set("X-Forwarded-Proto", "http")
		res := httptest.NewRecorder()

		h.ProtectedResourceMetadata(res, req)
		require.Equal(t, http.StatusOK, res.Code)
		assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))

		var body protectedResourceMetadata
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &body))
		assert.Equal(t, "https://myjournal.ink/mcp", body.Resource)
		assert.Equal(t, []string{"https://myjournal.ink"}, body.AuthorizationServers)
		assert.Equal(t, []string{"header"}, body.BearerMethodsSupported)
	})

	t.Run("authorization server metadata", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
		req.Host = "evil.example"
		res := httptest.NewRecorder()

		h.AuthorizationServerMetadata(res, req)
		require.Equal(t, http.StatusOK, res.Code)

		var body authorizationServerMetadata
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &body))
		assert.Equal(t, "https://myjournal.ink", body.Issuer)
		assert.Equal(t, "https://myjournal.ink/oauth/authorize", body.AuthorizationEndpoint)
		assert.Equal(t, "https://myjournal.ink/oauth/token", body.TokenEndpoint)
		assert.Equal(t, "https://myjournal.ink/oauth/register", body.RegistrationEndpoint)
		assert.Equal(t, []string{"code"}, body.ResponseTypesSupported)
		assert.Equal(t, []string{"authorization_code", "refresh_token"}, body.GrantTypesSupported)
		assert.Equal(t, []string{"none"}, body.TokenEndpointAuthMethodsSupported)
		assert.Equal(t, []string{"S256"}, body.CodeChallengeMethodsSupported)
	})
}

func TestOAuthRegisterClient(t *testing.T) {
	clk := &testutil.StubClock{Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	codec := session.NewCodec("0123456789abcdef0123456789abcdef")
	h := NewOAuthHandler(testutil.LocalBaseURL, codec, NewReplayStore(), NewRefreshTracker(), nil, clk)

	t.Run("valid registration", func(t *testing.T) {
		body := `{"client_name":"Claude","redirect_uris":["http://127.0.0.1:49152/callback","https://claude.ai/api/mcp/auth_callback"],"token_endpoint_auth_method":"none"}`
		req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
		res := httptest.NewRecorder()

		h.RegisterClient(res, req)
		require.Equal(t, http.StatusCreated, res.Code)
		assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))
		assert.Equal(t, "no-cache", res.Header().Get("Pragma"))

		var resp clientRegistrationResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &resp))
		assert.NotEmpty(t, resp.ClientID)
		assert.Equal(t, "Claude", resp.ClientName)
		assert.Equal(t, "none", resp.TokenEndpointAuthMethod)
		assert.Equal(t, clk.Now().Unix(), resp.ClientIDIssuedAt)

		decoded, err := codec.DecodeMCPClient(resp.ClientID)
		require.NoError(t, err)
		assert.Equal(t, "Claude", decoded.ClientName)
		assert.Equal(t, []string{"http://127.0.0.1:49152/callback", "https://claude.ai/api/mcp/auth_callback"}, decoded.RedirectURIs)
		assert.True(t, decoded.ValidAt(clk.Now()))
	})

	invalidCases := []struct {
		name       string
		body       string
		wantStatus int
		wantErr    string
	}{
		{
			name:       "rejects client secret auth method",
			body:       `{"client_name":"Bad","redirect_uris":["https://example.com/cb"],"token_endpoint_auth_method":"client_secret_basic"}`,
			wantStatus: http.StatusBadRequest,
			wantErr:    "invalid_client_metadata",
		},
		{
			name:       "rejects unsupported grant type",
			body:       `{"client_name":"Bad","redirect_uris":["https://example.com/cb"],"grant_types":["client_credentials"],"token_endpoint_auth_method":"none"}`,
			wantStatus: http.StatusBadRequest,
			wantErr:    "invalid_client_metadata",
		},
		{
			name:       "rejects non-loopback http redirect",
			body:       `{"client_name":"Bad","redirect_uris":["http://example.com/cb"],"token_endpoint_auth_method":"none"}`,
			wantStatus: http.StatusBadRequest,
			wantErr:    "invalid_redirect_uri",
		},
		{
			name:       "rejects https IP literal redirect",
			body:       `{"client_name":"Bad","redirect_uris":["https://127.0.0.1/cb"],"token_endpoint_auth_method":"none"}`,
			wantStatus: http.StatusBadRequest,
			wantErr:    "invalid_redirect_uri",
		},
		{
			name:       "rejects oversized client_name",
			body:       `{"client_name":"` + strings.Repeat("a", connection.MaxMCPClientNameBytes+1) + `","redirect_uris":["https://example.com/cb"],"token_endpoint_auth_method":"none"}`,
			wantStatus: http.StatusBadRequest,
			wantErr:    "invalid_client_metadata",
		},
		{
			name: "rejects client registration exceeding encoded client_id bound",
			body: `{"client_name":"Max","redirect_uris":[` +
				`"https://example.com/` + strings.Repeat("a", 450) + `",` +
				`"https://example.com/` + strings.Repeat("b", 450) + `",` +
				`"https://example.com/` + strings.Repeat("c", 450) + `"` +
				`],"token_endpoint_auth_method":"none"}`,
			wantStatus: http.StatusBadRequest,
			wantErr:    "invalid_client_metadata",
		},
		{
			name:       "rejects trailing JSON",
			body:       `{"client_name":"One","redirect_uris":["https://example.com/cb"]} {"extra":true}`,
			wantStatus: http.StatusBadRequest,
			wantErr:    "invalid_client_metadata",
		},
		{
			name:       "rejects oversized body",
			body:       `{"client_name":"` + strings.Repeat("a", maxOAuthBodyBytes) + `","redirect_uris":["https://example.com/cb"]}`,
			wantStatus: http.StatusRequestEntityTooLarge,
			wantErr:    "invalid_client_metadata",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(tc.body))
			res := httptest.NewRecorder()
			h.RegisterClient(res, req)
			assert.Equal(t, tc.wantStatus, res.Code)

			var errResp oauthErrorResponse
			require.NoError(t, json.Unmarshal(res.Body.Bytes(), &errResp))
			assert.Equal(t, tc.wantErr, errResp.Error)
		})
	}
}

func TestOAuthTokenExchangeAndRefresh(t *testing.T) {
	baseNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	clk := &testutil.StubClock{Time: baseNow}
	codec := session.NewCodec("0123456789abcdef0123456789abcdef")
	replay := NewReplayStore()
	registry := connection.NewRegistry(local.New(testutil.LocalBaseURL, t.TempDir()))
	validator := connection.NewService(registry, clk, nil)
	h := NewOAuthHandler(testutil.LocalBaseURL, codec, replay, NewRefreshTracker(), validator, clk)

	clientID, err := codec.EncodeMCPClient(connection.MCPClient{
		ClientName:   "Codex",
		RedirectURIs: []string{"http://localhost:8080/cb"},
		IssuedAt:     baseNow,
	})
	require.NoError(t, err)

	verifier := strings.Repeat("a", 43)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	sess := connection.Session{
		Connection: connection.Connection{
			ProviderID:   connection.LocalID,
			AccountID:    "dev",
			AccountEmail: "dev@localhost",
			Credentials:  "local-dev-user",
		},
		IssuedAt: baseNow,
	}

	authCodeValue, err := codec.EncodeMCPAuthCode(connection.MCPAuthCode{
		ID:            "jti-abc",
		Session:       sess,
		ClientID:      clientID,
		RedirectURI:   "http://localhost:8080/cb",
		CodeChallenge: challenge,
		Resource:      testutil.LocalBaseURL + "/mcp",
		ExpiresAt:     baseNow.Add(connection.MCPAuthCodeLifetime),
	})
	require.NoError(t, err)

	postForm := func(values url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res := httptest.NewRecorder()
		h.ExchangeToken(res, req)
		return res
	}

	// Wrong PKCE verifier fails without consuming the auth code.
	badPKCE := postForm(url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {authCodeValue},
		"redirect_uri":  {"http://localhost:8080/cb"},
		"client_id":     {clientID},
		"code_verifier": {strings.Repeat("b", 43)},
	})
	assert.Equal(t, http.StatusBadRequest, badPKCE.Code)
	assert.Equal(t, "no-store", badPKCE.Header().Get("Cache-Control"))
	assert.Equal(t, "no-cache", badPKCE.Header().Get("Pragma"))

	// Wrong redirect_uri or resource fails.
	badRedirect := postForm(url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {authCodeValue},
		"redirect_uri":  {"http://localhost:8080/other"},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	})
	assert.Equal(t, http.StatusBadRequest, badRedirect.Code)

	badResource := postForm(url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {authCodeValue},
		"redirect_uri":  {"http://localhost:8080/cb"},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {"https://evil.example/mcp"},
	})
	assert.Equal(t, http.StatusBadRequest, badResource.Code)

	// Valid exchange issues 1h access_token and 30d refresh_token.
	okRes := postForm(url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {authCodeValue},
		"redirect_uri":  {"http://localhost:8080/cb"},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {testutil.LocalBaseURL + "/mcp"},
	})
	require.Equal(t, http.StatusOK, okRes.Code)
	assert.Equal(t, "no-store", okRes.Header().Get("Cache-Control"))
	assert.Equal(t, "no-cache", okRes.Header().Get("Pragma"))

	var tokens tokenSuccessResponse
	require.NoError(t, json.Unmarshal(okRes.Body.Bytes(), &tokens))
	assert.Equal(t, "Bearer", tokens.TokenType)
	assert.Equal(t, int64(3600), tokens.ExpiresIn)

	access, err := codec.DecodeMCPAccessToken(tokens.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, baseNow.Add(connection.MCPAccessTokenLifetime), access.ExpiresAt)
	assert.Equal(t, testutil.LocalBaseURL+"/mcp", access.Resource)

	refresh, err := codec.DecodeMCPRefreshToken(tokens.RefreshToken)
	require.NoError(t, err)
	assert.Equal(t, baseNow, refresh.Session.IssuedAt)
	assert.NotEmpty(t, refresh.FamilyID)
	assert.Equal(t, 1, refresh.Generation)

	// Replaying the same auth code is rejected.
	replayedRes := postForm(url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {authCodeValue},
		"redirect_uri":  {"http://localhost:8080/cb"},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	})
	assert.Equal(t, http.StatusBadRequest, replayedRes.Code)

	// Advance 29d23h30m; refresh issues rotated access_token capped at Session.IssuedAt + 30d (30m remaining).
	clk.Time = baseNow.Add(connection.Lifetime - 30*time.Minute)
	refreshRes := postForm(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tokens.RefreshToken},
		"client_id":     {clientID},
		"resource":      {testutil.LocalBaseURL + "/mcp"},
	})
	require.Equal(t, http.StatusOK, refreshRes.Code)

	var refreshed tokenSuccessResponse
	require.NoError(t, json.Unmarshal(refreshRes.Body.Bytes(), &refreshed))
	assert.Equal(t, int64(1800), refreshed.ExpiresIn)

	refreshedAccess, err := codec.DecodeMCPAccessToken(refreshed.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, baseNow.Add(connection.Lifetime), refreshedAccess.ExpiresAt)

	rotatedRefresh, err := codec.DecodeMCPRefreshToken(refreshed.RefreshToken)
	require.NoError(t, err)
	assert.Equal(t, baseNow, rotatedRefresh.Session.IssuedAt)
	assert.Equal(t, refresh.FamilyID, rotatedRefresh.FamilyID)
	assert.Equal(t, 2, rotatedRefresh.Generation)

	// Advance to Session.IssuedAt + 30d: refresh token is now expired.
	clk.Time = baseNow.Add(connection.Lifetime)
	expiredRefresh := postForm(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshed.RefreshToken},
	})
	assert.Equal(t, http.StatusBadRequest, expiredRefresh.Code)
}

func TestOAuthTokenReplayCapacityAndProviderRevocation(t *testing.T) {
	baseNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	clk := &testutil.StubClock{Time: baseNow}
	codec := session.NewCodec("0123456789abcdef0123456789abcdef")
	replay := NewReplayStoreWithLimit(1)
	require.NoError(t, replay.Consume("occupied", baseNow.Add(time.Minute), baseNow))

	googleProv, err := google.New(google.Config{ClientID: "cid", ClientSecret: "csec", BaseURL: "https://myjournal.ink"})
	require.NoError(t, err)
	registry := connection.NewRegistry(googleProv)
	validator := connection.NewService(registry, clk, nil)
	h := NewOAuthHandler("https://myjournal.ink", codec, replay, NewRefreshTracker(), validator, clk)

	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	sess := connection.Session{
		Connection: connection.Connection{ProviderID: connection.GoogleID, AccountID: "sub-1", Credentials: "malformed"},
		IssuedAt:   baseNow,
	}

	codeValue, err := codec.EncodeMCPAuthCode(connection.MCPAuthCode{
		ID:            "jti-new",
		Session:       sess,
		ClientID:      "client-1",
		RedirectURI:   "https://example.com/cb",
		CodeChallenge: challenge,
		Resource:      "https://myjournal.ink/mcp",
		ExpiresAt:     baseNow.Add(time.Minute),
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {codeValue},
		"redirect_uri":  {"https://example.com/cb"},
		"client_id":     {"client-1"},
		"code_verifier": {verifier},
	}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res := httptest.NewRecorder()
	h.ExchangeToken(res, req)
	assert.Equal(t, http.StatusServiceUnavailable, res.Code)

	// Invalid/revoked Google credentials fail refresh_token exchange.
	refreshVal, err := codec.EncodeMCPRefreshToken(connection.MCPRefreshToken{
		Session:    sess,
		ClientID:   "client-1",
		Resource:   "https://myjournal.ink/mcp",
		FamilyID:   "fam-rev",
		Generation: 1,
	})
	require.NoError(t, err)

	refreshReq := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshVal},
	}.Encode()))
	refreshReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	refreshRes := httptest.NewRecorder()
	h.ExchangeToken(refreshRes, refreshReq)
	assert.Equal(t, http.StatusBadRequest, refreshRes.Code)

	// Canceled context / deadline exceeded maps to 503 temporarily_unavailable.
	ctx, cancel := context.WithDeadline(context.Background(), baseNow.Add(-time.Second))
	defer cancel()
	deadlineReq := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshVal},
	}.Encode())).WithContext(ctx)
	deadlineReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	deadlineRes := httptest.NewRecorder()
	h.ExchangeToken(deadlineRes, deadlineReq)
	assert.Equal(t, http.StatusServiceUnavailable, deadlineRes.Code)
}

func TestOAuthRefreshTokenReplayRevokesFamily(t *testing.T) {
	baseNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	clk := &testutil.StubClock{Time: baseNow}
	codec := session.NewCodec("0123456789abcdef0123456789abcdef")
	replay := NewReplayStore()
	tracker := NewRefreshTracker()
	registry := connection.NewRegistry(local.New(testutil.LocalBaseURL, t.TempDir()))
	validator := connection.NewService(registry, clk, nil)
	h := NewOAuthHandler(testutil.LocalBaseURL, codec, replay, tracker, validator, clk)

	clientID, err := codec.EncodeMCPClient(connection.MCPClient{
		ClientName:   "Codex",
		RedirectURIs: []string{"http://localhost:8080/cb"},
		IssuedAt:     baseNow,
	})
	require.NoError(t, err)

	verifier := strings.Repeat("a", 43)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	sess := connection.Session{
		Connection: connection.Connection{
			ProviderID:   connection.LocalID,
			AccountID:    "dev",
			AccountEmail: "dev@localhost",
			Credentials:  "local-dev-user",
		},
		IssuedAt: baseNow,
	}

	codeVal, err := codec.EncodeMCPAuthCode(connection.MCPAuthCode{
		ID:            "jti-family-replay",
		Session:       sess,
		ClientID:      clientID,
		RedirectURI:   "http://localhost:8080/cb",
		CodeChallenge: challenge,
		Resource:      testutil.LocalBaseURL + "/mcp",
		ExpiresAt:     baseNow.Add(connection.MCPAuthCodeLifetime),
	})
	require.NoError(t, err)

	postForm := func(values url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res := httptest.NewRecorder()
		h.ExchangeToken(res, req)
		return res
	}

	initRes := postForm(url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {codeVal},
		"redirect_uri":  {"http://localhost:8080/cb"},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	})
	require.Equal(t, http.StatusOK, initRes.Code)
	var pair1 tokenSuccessResponse
	require.NoError(t, json.Unmarshal(initRes.Body.Bytes(), &pair1))

	rotRes := postForm(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pair1.RefreshToken},
		"client_id":     {clientID},
	})
	require.Equal(t, http.StatusOK, rotRes.Code)
	var pair2 tokenSuccessResponse
	require.NoError(t, json.Unmarshal(rotRes.Body.Bytes(), &pair2))

	// Replaying generation 1 fails with invalid_grant and revokes the family.
	replayOldRes := postForm(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pair1.RefreshToken},
		"client_id":     {clientID},
	})
	assert.Equal(t, http.StatusBadRequest, replayOldRes.Code)
	var replayErr oauthErrorResponse
	require.NoError(t, json.Unmarshal(replayOldRes.Body.Bytes(), &replayErr))
	assert.Equal(t, "invalid_grant", replayErr.Error)

	// Legitimate generation 2 token is now also rejected because its family is revoked.
	revokedRes := postForm(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {pair2.RefreshToken},
		"client_id":     {clientID},
	})
	assert.Equal(t, http.StatusBadRequest, revokedRes.Code)
	var revokedErr oauthErrorResponse
	require.NoError(t, json.Unmarshal(revokedRes.Body.Bytes(), &revokedErr))
	assert.Equal(t, "invalid_grant", revokedErr.Error)
}

func TestOAuthRefreshReplayDuringProviderOutageStillRevokesFamily(t *testing.T) {
	baseNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	clk := &testutil.StubClock{Time: baseNow}
	codec := session.NewCodec("0123456789abcdef0123456789abcdef")
	replay := NewReplayStore()
	tracker := NewRefreshTracker()
	registry := connection.NewRegistry(local.New(testutil.LocalBaseURL, t.TempDir()))
	validator := connection.NewService(registry, clk, nil)
	h := NewOAuthHandler(testutil.LocalBaseURL, codec, replay, tracker, validator, clk)

	clientID, err := codec.EncodeMCPClient(connection.MCPClient{
		ClientName:   "Codex",
		RedirectURIs: []string{"http://localhost:8080/cb"},
		IssuedAt:     baseNow,
	})
	require.NoError(t, err)

	sess := connection.Session{
		Connection: connection.Connection{
			ProviderID:   connection.LocalID,
			AccountID:    "dev",
			AccountEmail: "dev@localhost",
			Credentials:  "local-dev-user",
		},
		IssuedAt: baseNow,
	}

	gen1, err := codec.EncodeMCPRefreshToken(connection.MCPRefreshToken{
		Session:    sess,
		ClientID:   clientID,
		Resource:   testutil.LocalBaseURL + "/mcp",
		FamilyID:   "fam-outage",
		Generation: 1,
	})
	require.NoError(t, err)
	gen2, err := codec.EncodeMCPRefreshToken(connection.MCPRefreshToken{
		Session:    sess,
		ClientID:   clientID,
		Resource:   testutil.LocalBaseURL + "/mcp",
		FamilyID:   "fam-outage",
		Generation: 2,
	})
	require.NoError(t, err)

	require.NoError(t, tracker.Use("fam-outage", 1, connection.BoundRefreshExpiry(baseNow), baseNow))

	// Unused generation 2 during a provider outage returns 503 without burning generation 2.
	expiredCtx, cancel := context.WithDeadline(context.Background(), baseNow.Add(-time.Second))
	defer cancel()
	outageGen2Req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {gen2},
		"client_id":     {clientID},
	}.Encode())).WithContext(expiredCtx)
	outageGen2Req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	outageGen2Res := httptest.NewRecorder()
	h.ExchangeToken(outageGen2Res, outageGen2Req)
	assert.Equal(t, http.StatusServiceUnavailable, outageGen2Res.Code)
	require.NoError(t, tracker.CheckReplay("fam-outage", 2, baseNow))

	// Replaying superseded generation 1 during the outage still detects replay and revokes the family.
	outageGen1Req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {gen1},
		"client_id":     {clientID},
	}.Encode())).WithContext(expiredCtx)
	outageGen1Req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	outageGen1Res := httptest.NewRecorder()
	h.ExchangeToken(outageGen1Res, outageGen1Req)
	assert.Equal(t, http.StatusBadRequest, outageGen1Res.Code)

	// Once the provider recovers, generation 2 is rejected because the family was revoked.
	recoveredReq := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {gen2},
		"client_id":     {clientID},
	}.Encode()))
	recoveredReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recoveredRes := httptest.NewRecorder()
	h.ExchangeToken(recoveredRes, recoveredReq)
	assert.Equal(t, http.StatusBadRequest, recoveredRes.Code)
}
