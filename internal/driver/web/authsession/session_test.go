package authsession

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driven/session"
)

func TestSessionPolicyAndCookieLifecycle(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	secret := "synthetic-key"
	current := provider.Session{Connection: provider.Connection{ProviderID: provider.LocalID, AccountID: "test"}, IssuedAt: now}
	value, err := session.Encode(secret, current)
	require.NoError(t, err)
	p := newMockProvider(t)
	p.EXPECT().ID().Return(provider.LocalID)
	registry := provider.NewRegistry(p)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(Cookie(value, now, true))
	_, err = Read(r, session.NewCodec(secret), registry, now)
	require.NoError(t, err)
	if _, err := Read(r, session.NewCodec(secret), registry, now.Add(provider.Lifetime)); err == nil {
		t.Fatal("expired session accepted")
	}
	if _, err := Read(r, session.NewCodec(secret), provider.NewRegistry(), now); err == nil {
		t.Fatal("disabled provider accepted")
	}
	for _, v := range []string{value, ""} {
		c := Cookie(v, now, true)
		if !c.Secure || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode {
			t.Fatal("cookie policy drift")
		}
		if v == "" && c.MaxAge != -1 {
			t.Fatal("clear cookie did not expire")
		}
	}
}

func TestReadMapsInjectedCodecFailureToAuthenticationRequired(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{Name: CookieName, Value: "synthetic"})
	codec := newMockCodec(t)
	codec.EXPECT().Decode("synthetic").Return(provider.Session{}, errors.New("synthetic decoding failure")).Once()
	_, err := Read(request, codec, provider.NewRegistry(), time.Now())
	if !errors.Is(err, journal.ErrAuthRequired) {
		t.Fatalf("error = %v, want authentication required", err)
	}
}

func TestMCPAuthorizeCookieLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	codec := session.NewCodec("synthetic-key")
	tx := provider.MCPAuthorizeTx{
		ClientID:      "client-1",
		RedirectURI:   "https://client.example/callback",
		State:         "state-1",
		CodeChallenge: "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
		Resource:      "https://myjournal.ink/mcp",
		Nonce:         "nonce-1",
		IssuedAt:      now,
	}
	encoded, err := codec.EncodeMCPAuthorizeTx(tx)
	require.NoError(t, err)

	cookie := MCPAuthCookie(encoded, now, true)
	assert.Equal(t, MCPAuthCookieName, cookie.Name)
	assert.Equal(t, "/", cookie.Path)
	assert.True(t, cookie.HttpOnly)
	assert.True(t, cookie.Secure)
	assert.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
	assert.Equal(t, int(provider.LoginLifetime.Seconds()), cookie.MaxAge)
	assert.True(t, cookie.Expires.Equal(now.Add(provider.LoginLifetime)))

	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
	_, present, err := ReadMCPAuthorizeTx(req, codec, now)
	assert.False(t, present)
	require.NoError(t, err)

	req.AddCookie(cookie)
	got, present, err := ReadMCPAuthorizeTx(req, codec, now)
	assert.True(t, present)
	require.NoError(t, err)
	assert.Equal(t, tx, got)

	_, present, err = ReadMCPAuthorizeTx(req, codec, now.Add(provider.LoginLifetime))
	assert.True(t, present)
	require.ErrorIs(t, err, journal.ErrAuthRequired)

	_, present, err = ReadMCPAuthorizeTx(req, nil, now)
	assert.True(t, present)
	require.ErrorIs(t, err, journal.ErrAuthRequired)

	rec := httptest.NewRecorder()
	ClearMCPAuthorizeTx(rec, true)
	cleared := rec.Result().Cookies()
	require.Len(t, cleared, 1)
	assert.Equal(t, MCPAuthCookieName, cleared[0].Name)
	assert.Empty(t, cleared[0].Value)
	assert.Equal(t, "/", cleared[0].Path)
	assert.True(t, cleared[0].HttpOnly)
	assert.True(t, cleared[0].Secure)
	assert.Equal(t, http.SameSiteLaxMode, cleared[0].SameSite)
	assert.Equal(t, -1, cleared[0].MaxAge)
}
