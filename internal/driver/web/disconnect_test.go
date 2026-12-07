package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"myjournal-app/internal/config"
	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driver/web/api"
	"myjournal-app/internal/driver/web/authsession"
	"myjournal-app/internal/testutil"
)

func TestDisconnectRevokesBeforeClearingSession(t *testing.T) {
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   api.ErrorCode
	}{
		{"success", nil, 204, ""},
		{"unavailable", fmt.Errorf("private adapter context: %w", journal.ErrUnavailable), 503, api.ErrorCodeTemporarilyUnavailable},
		{"reconnect", fmt.Errorf("private adapter context: %w", journal.ErrAuthRequired), 401, api.ErrorCodeUnauthorized},
		{"unexpected", fmt.Errorf("private adapter failure"), 500, api.ErrorCodeInternalError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newMockProvider(t)
			p.EXPECT().ID().Return("local")
			p.EXPECT().Revoke(mock.Anything, mock.MatchedBy(func(c provider.Connection) bool { return c.AccountID == "dev" })).Return(tc.err).Once()
			cfg := config.Config{SessionKey: "test-key", CookieSecure: true}
			router := newTestRouter(cfg, provider.NewRegistry(p), testutil.StubClock{Time: now}, nil)
			r := httptest.NewRequest(http.MethodPost, "/api/v1/disconnect", nil)
			addLocalSessionCookie(t, r, cfg.SessionKey, now)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			assert.Equal(t, tc.status, w.Code)
			cookies := w.Result().Cookies()
			if tc.err != nil {
				checkAPIError(t, w, tc.status, tc.code)
				if len(cookies) != 0 || strings.Contains(w.Body.String(), "private") {
					t.Fatal("failure cleared session or exposed adapter details")
				}
			} else {
				if w.Body.Len() != 0 || len(cookies) != 1 {
					t.Fatal("disconnect must return empty 204 and clear session")
				}
				cookie := cookies[0]
				if cookie.Name != authsession.CookieName || cookie.MaxAge != -1 || cookie.Value != "" || cookie.Path != "/" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
					t.Fatal("incorrect cookie removal attributes")
				}
			}
		})
	}
}

func TestDisconnectRejectsUnauthenticatedAndCrossOriginRequests(t *testing.T) {
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                string
		cookie, crossOrigin bool
		issued              time.Time
		status              int
		code                api.ErrorCode
	}{
		{"missing session", false, false, now, 401, api.ErrorCodeUnauthorized},
		{"expired session", true, false, now.Add(-provider.Lifetime), 401, api.ErrorCodeUnauthorized},
		{"cross-origin", true, true, now, 403, api.ErrorCodeCrossOriginForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newMockProvider(t)
			p.EXPECT().ID().Return("local")
			cfg := config.Config{SessionKey: "test-key"}
			router := newTestRouter(cfg, provider.NewRegistry(p), testutil.StubClock{Time: now}, nil)
			r := httptest.NewRequest(http.MethodPost, "/api/v1/disconnect", nil)
			if tc.cookie {
				addLocalSessionCookie(t, r, cfg.SessionKey, tc.issued)
			}
			if tc.crossOrigin {
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			checkAPIError(t, w, tc.status, tc.code)
			if len(w.Result().Cookies()) != 0 {
				t.Fatal("rejected request mutated provider/session")
			}
		})
	}
}
