package handler

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driven/session"
	"myjournal-app/internal/driver/web/api"
	"myjournal-app/internal/driver/web/authsession"
)

func TestBrowserLoginHandoff(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	p := newMockProvider(t)
	p.EXPECT().ID().Return("google")
	p.EXPECT().RequiresLoginFlow().Return(true)
	var loginRequest provider.LoginRequest
	var callback provider.LoginCallback
	calls := 0
	p.EXPECT().Begin(mock.Anything, mock.Anything).Run(func(_ context.Context, r provider.LoginRequest) { loginRequest = r }).Return("https://example.com/authorize", nil).Once()
	p.EXPECT().Complete(mock.Anything, mock.Anything).Run(func(_ context.Context, c provider.LoginCallback) { calls++; callback = c }).Return(provider.Connection{ProviderID: "google", AccountID: "test"}, nil).Once()
	s := &Server{cfg: Options{Codec: session.NewCodec("test-key"), CookieSecure: true}, registry: provider.NewRegistry(p), now: func() time.Time { return now }}
	s.connections = provider.NewService(s.registry, testClock(s.now), rand.Reader)
	w := httptest.NewRecorder()
	s.StartProviderLogin(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/google/login", nil), "google", api.StartProviderLoginParams{})
	if w.Code != 302 {
		t.Fatalf("login status %d", w.Code)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("missing pending cookie")
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != authsession.LoginCookiePath || cookie.MaxAge != 600 {
		t.Fatal("incorrect pending cookie flags")
	}
	flow, err := session.DecodeLoginFlow("test-key", cookie.Value)
	if err != nil || flow.State != loginRequest.State || flow.Verifier != loginRequest.Verifier || flow.Nonce != loginRequest.Nonce {
		t.Fatal("provider handoff lost pending secrets")
	}
	otherFlow := flow
	otherFlow.ProviderID = "other"
	otherValue, err := session.EncodeLoginFlow("test-key", otherFlow)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, query string
		cookie      *http.Cookie
		clock       time.Time
		want        int
	}{
		{"valid", "code=test&state=" + flow.State, cookie, now, 302},
		{"missing cookie", "code=test&state=" + flow.State, nil, now, 401},
		{"wrong state", "code=test&state=wrong", cookie, now, 401},
		{"missing code", "state=" + flow.State, cookie, now, 401},
		{"duplicate state", "code=test&state=" + flow.State + "&state=" + flow.State, cookie, now, 401},
		{"duplicate code", "code=test&code=test&state=" + flow.State, cookie, now, 401},
		{"denied", "code=test&state=" + flow.State + "&error=access_denied", cookie, now, 401},
		{"expired", "code=test&state=" + flow.State, cookie, now.Add(provider.LoginLifetime), 401},
		{"future issuance", "code=test&state=" + flow.State, cookie, now.Add(-time.Second), 401},
		{"wrong provider", "code=test&state=" + flow.State, &http.Cookie{Name: authsession.LoginCookieName, Value: otherValue}, now, 401},
		{"tampered", "code=test&state=" + flow.State, &http.Cookie{Name: authsession.LoginCookieName, Value: "invalid"}, now, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.now = func() time.Time { return tc.clock }
			s.connections = provider.NewService(s.registry, testClock(s.now), rand.Reader)
			r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/google/callback?"+tc.query, nil)
			if tc.cookie != nil {
				r.AddCookie(tc.cookie)
			}
			q, _ := url.ParseQuery(tc.query)
			code, state := q.Get("code"), q.Get("state")
			before := calls
			w := httptest.NewRecorder()
			s.connections = provider.NewService(s.registry, testClock(s.now), rand.Reader)
			s.CompleteProviderLogin(w, r, "google", api.CompleteProviderLoginParams{Code: &code, State: &state})
			if w.Code != tc.want {
				t.Fatalf("status %d want %d", w.Code, tc.want)
			}
			if tc.want == 302 {
				if calls != before+1 || callback.Code != "test" || callback.Verifier != flow.Verifier || callback.Nonce != flow.Nonce {
					t.Fatal("incorrect exchange handoff")
				}
			} else if calls != before {
				t.Fatal("invalid callback reached exchange")
			}
			cleared := false
			for _, c := range w.Result().Cookies() {
				if c.Name == authsession.LoginCookieName && c.MaxAge < 0 {
					cleared = true
				}
				if tc.want != 302 && c.Name == authsession.CookieName {
					t.Fatal("failed login changed session")
				}
			}
			if !cleared {
				t.Fatal("pending cookie not consumed")
			}
		})
	}
}

func TestLoginExchangeOutagePreservesSession(t *testing.T) {
	now := time.Now().UTC()
	flow, err := provider.NewLoginFlow("google", now, rand.Reader)
	require.NoError(t, err)
	value, err := session.EncodeLoginFlow("key", flow)
	require.NoError(t, err)
	p := newMockProvider(t)
	p.EXPECT().ID().Return("google")
	p.EXPECT().RequiresLoginFlow().Return(true)
	p.EXPECT().Complete(mock.Anything, mock.Anything).Return(provider.Connection{}, journal.ErrUnavailable).Once()
	s := &Server{cfg: Options{Codec: session.NewCodec("key")}, registry: provider.NewRegistry(p), now: func() time.Time { return now }}
	code, state := "code", flow.State
	r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/google/callback?code=code&state="+state, nil)
	r.AddCookie(&http.Cookie{Name: authsession.LoginCookieName, Value: value})
	w := httptest.NewRecorder()
	s.connections = provider.NewService(s.registry, testClock(s.now), rand.Reader)
	s.CompleteProviderLogin(w, r, "google", api.CompleteProviderLoginParams{Code: &code, State: &state})
	if w.Code != http.StatusBadGateway {
		t.Fatalf("outage status %d", w.Code)
	}
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == authsession.CookieName {
			t.Fatal("outage changed existing session")
		}
	}
}

func TestLoginDiagnosticsAllowOnlyKnownStages(t *testing.T) {
	old := slog.Default()
	defer slog.SetDefault(old)
	var output bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	logLoginRejection(provider.LoginStage("synthetic-sensitive-value"))
	if output.Len() != 0 {
		t.Fatal("unrecognized diagnostic logged")
	}
	logLoginRejection(provider.LoginClaims)
	if !strings.Contains(output.String(), `"stage":"claims"`) || strings.Contains(output.String(), "synthetic-sensitive-value") {
		t.Fatal("unexpected diagnostic")
	}
}

func TestBrowserLoginFailureRecovery(t *testing.T) {
	for _, denied := range []bool{true, false} {
		t.Run(fmt.Sprint(denied), func(t *testing.T) {
			now := time.Now().UTC()
			flow, err := provider.NewLoginFlow("google", now, rand.Reader)
			require.NoError(t, err)
			encoded, err := session.EncodeLoginFlow("key", flow)
			require.NoError(t, err)
			p := newMockProvider(t)
			p.EXPECT().ID().Return("google")
			p.EXPECT().RequiresLoginFlow().Return(true)
			if !denied {
				p.EXPECT().Complete(mock.Anything, mock.Anything).Return(provider.Connection{}, &provider.LoginError{Stage: provider.LoginGrant, Err: journal.ErrAuthRequired}).Once()
			}
			s := &Server{cfg: Options{Codec: session.NewCodec("key")}, registry: provider.NewRegistry(p), now: func() time.Time { return now }}
			s.connections = provider.NewService(s.registry, testClock(s.now), rand.Reader)
			query := "code=synthetic-code&state=" + flow.State
			if denied {
				query = "error=access_denied&state=" + flow.State
			}
			r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/google/callback?"+query, nil)
			r.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9")
			r.AddCookie(&http.Cookie{Name: authsession.LoginCookieName, Value: encoded})
			code, state := "synthetic-code", flow.State
			w := httptest.NewRecorder()
			s.CompleteProviderLogin(w, r, "google", api.CompleteProviderLoginParams{Code: &code, State: &state})
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/sign-in-failed" {
				t.Fatalf("status=%d location=%q", w.Code, w.Header().Get("Location"))
			}
			if strings.Contains(w.Body.String(), flow.State) || strings.Contains(w.Body.String(), "synthetic-code") {
				t.Fatal("callback secrets reflected")
			}
			cleared := false
			for _, cookie := range w.Result().Cookies() {
				if cookie.Name == authsession.CookieName {
					t.Fatal("failure changed session")
				}
				if cookie.Name == authsession.LoginCookieName && cookie.MaxAge < 0 {
					cleared = true
				}
			}
			if !cleared {
				t.Fatal("pending login cookie retained")
			}

		})
	}
}

func TestLoginFailureContentNegotiation(t *testing.T) {
	for _, accept := range []string{"", "application/json", "text/html;q=0", "text/html;q=invalid"} {
		t.Run(accept, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/google/callback", nil)
			r.Header.Set("Accept", accept)
			w := httptest.NewRecorder()
			(&Server{}).writeLoginFailure(w, r, http.StatusUnauthorized, "synthetic failure")
			if w.Code != http.StatusUnauthorized || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("status=%d type=%q", w.Code, w.Header().Get("Content-Type"))
			}
		})
	}
}

func TestCompleteProviderLoginMCPAuthorizeRedirect(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	codec := session.NewCodec("test-key")
	validTx := provider.MCPAuthorizeTx{
		ClientID:      "client-1",
		RedirectURI:   "https://client.example/cb",
		State:         "state-1",
		CodeChallenge: "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
		Resource:      "https://myjournal.ink/mcp",
		Nonce:         "nonce-1",
		IssuedAt:      now,
	}
	validCookieValue, err := codec.EncodeMCPAuthorizeTx(validTx)
	require.NoError(t, err)
	expiredTx := validTx
	expiredTx.IssuedAt = now.Add(-provider.LoginLifetime)
	expiredCookieValue, err := codec.EncodeMCPAuthorizeTx(expiredTx)
	require.NoError(t, err)
	wrongPurposeValue, err := codec.Encode(provider.Session{
		Connection: provider.Connection{ProviderID: "local", AccountID: "dev"},
		IssuedAt:   now,
	})
	require.NoError(t, err)

	for _, tc := range []struct {
		name           string
		requiresFlow   bool
		mcpCookie      string
		wantLocation   string
		wantClearedMCP bool
	}{
		{name: "no mcp cookie", requiresFlow: false, wantLocation: "/"},
		{name: "local with valid mcp cookie", requiresFlow: false, mcpCookie: validCookieValue, wantLocation: "/oauth/authorize"},
		{name: "google with valid mcp cookie", requiresFlow: true, mcpCookie: validCookieValue, wantLocation: "/oauth/authorize"},
		{name: "expired mcp cookie cleared", requiresFlow: false, mcpCookie: expiredCookieValue, wantLocation: "/", wantClearedMCP: true},
		{name: "wrong purpose mcp cookie cleared", requiresFlow: false, mcpCookie: wrongPurposeValue, wantLocation: "/", wantClearedMCP: true},
		{name: "tampered mcp cookie cleared", requiresFlow: false, mcpCookie: "tampered", wantLocation: "/", wantClearedMCP: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newMockProvider(t)
			p.EXPECT().ID().Return("test")
			p.EXPECT().RequiresLoginFlow().Return(tc.requiresFlow)
			p.EXPECT().Complete(mock.Anything, mock.Anything).Return(provider.Connection{ProviderID: "test", AccountID: "acct-1"}, nil).Once()

			s := &Server{
				cfg:      Options{Codec: codec, MCPAuthorizeCodec: codec, CookieSecure: true},
				registry: provider.NewRegistry(p),
				now:      func() time.Time { return now },
			}
			s.connections = provider.NewService(s.registry, testClock(s.now), rand.Reader)

			target := "/api/v1/auth/test/callback"
			params := api.CompleteProviderLoginParams{}
			var loginCookie *http.Cookie
			if tc.requiresFlow {
				flow, flowErr := provider.NewLoginFlow("test", now, rand.Reader)
				require.NoError(t, flowErr)
				encodedFlow, flowErr := codec.EncodeLoginFlow(flow)
				require.NoError(t, flowErr)
				loginCookie = &http.Cookie{Name: authsession.LoginCookieName, Value: encodedFlow}
				code, state := "auth-code", flow.State
				params = api.CompleteProviderLoginParams{Code: &code, State: &state}
				target += "?code=auth-code&state=" + url.QueryEscape(flow.State)
			}

			r := httptest.NewRequest(http.MethodGet, target, nil)
			if loginCookie != nil {
				r.AddCookie(loginCookie)
			}
			if tc.mcpCookie != "" {
				r.AddCookie(&http.Cookie{Name: authsession.MCPAuthCookieName, Value: tc.mcpCookie})
			}

			w := httptest.NewRecorder()
			s.CompleteProviderLogin(w, r, "test", params)

			assert.Equal(t, http.StatusFound, w.Code)
			assert.Equal(t, tc.wantLocation, w.Header().Get("Location"))

			var hasSession, clearedMCP bool
			for _, c := range w.Result().Cookies() {
				if c.Name == authsession.CookieName && c.Value != "" {
					hasSession = true
				}
				if c.Name == authsession.MCPAuthCookieName {
					assert.Equal(t, -1, c.MaxAge)
					assert.Empty(t, c.Value)
					assert.True(t, c.Secure)
					clearedMCP = true
				}
			}
			assert.True(t, hasSession)
			assert.Equal(t, tc.wantClearedMCP, clearedMCP)
		})
	}
}
