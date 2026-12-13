package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"myjournal-app/internal/config"
	provider "myjournal-app/internal/core/connection"
	localProvider "myjournal-app/internal/driven/provider/local"
	"myjournal-app/internal/driven/session"
	"myjournal-app/internal/testutil"
)

func TestExpiredSessionsRejectedByPagesAndAPI(t *testing.T) {
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "test-key"}
	router := newTestRouter(cfg, provider.NewRegistry(localProvider.New(cfg.BaseURL, "")), testutil.StubClock{Time: now}, nil)
	for _, issued := range []time.Time{now.Add(-provider.Lifetime), now.Add(time.Second), {}} {
		for _, tc := range []struct {
			path   string
			status int
		}{{"/entries/today", 303}, {"/settings", 200}, {"/api/v1/entries/2026-10-09", 401}} {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			addLocalSessionCookie(t, req, cfg.SessionKey, issued)
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if tc.path == "/settings" && (strings.Contains(res.Body.String(), "data-sign-out") || strings.Contains(res.Body.String(), "data-disconnect")) {
				t.Fatal("invalid/expired session must not expose account controls")
			}
			if res.Code != tc.status {
				t.Fatalf("issued=%v path=%s status=%d", issued, tc.path, res.Code)
			}
		}
	}
}

func TestCrossOriginMutationsRejectedBeforeCookieChanges(t *testing.T) {
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "test-key"}
	router := newTestRouter(cfg, provider.NewRegistry(localProvider.New(cfg.BaseURL, "")), testutil.StubClock{Time: time.Now()}, nil)
	for _, tc := range []struct{ method, path string }{{"POST", "/api/v1/logout"}, {"PUT", "/api/v1/entries/2026-10-09"}, {"DELETE", "/api/v1/entries/2026-10-09"}} {
		for _, header := range []string{"Origin", "Sec-Fetch-Site"} {
			req := httptest.NewRequest(tc.method, testutil.LocalBaseURL+tc.path, nil)
			if header == "Origin" {
				req.Header.Set(header, "https://other.example")
			} else {
				req.Header.Set(header, "cross-site")
			}
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != 403 || len(res.Result().Cookies()) != 0 {
				t.Fatalf("%s %s status=%d", tc.method, header, res.Code)
			}
		}
	}
	for _, site := range []string{"same-origin", ""} {
		req := httptest.NewRequest(http.MethodPost, testutil.LocalBaseURL+"/api/v1/logout", nil)
		req.Header.Set("Sec-Fetch-Site", site)
		req.Header.Set("Origin", cfg.BaseURL)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != 302 {
			t.Fatalf("same-origin logout status=%d", res.Code)
		}
	}
}

func TestLoginCookieHasFixedExpiry(t *testing.T) {
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "test-key", CookieSecure: true}
	router := newTestRouter(cfg, provider.NewRegistry(localProvider.New(cfg.BaseURL, "")), testutil.StubClock{Time: now}, nil)
	res := httptest.NewRecorder()
	router.ServeHTTP(res, httptest.NewRequest(http.MethodGet, localProvider.CallbackPath, nil))
	cookies := res.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies=%d", len(cookies))
	}
	cookie := cookies[0]
	if !cookie.Expires.Equal(now.Add(provider.Lifetime)) || cookie.MaxAge != int(provider.Lifetime.Seconds()) || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("incorrect cookie attributes")
	}
	decoded, err := session.Decode(cfg.SessionKey, cookie.Value)
	if err != nil || !decoded.IssuedAt.Equal(now) {
		t.Fatalf("issuance mismatch: %v", err)
	}
}

func TestSecurityHeadersAndExternalScripts(t *testing.T) {
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "test-key"}
	router := newTestRouter(cfg, provider.NewRegistry(localProvider.New(cfg.BaseURL, "")), testutil.StubClock{Time: time.Now()}, nil)
	directives := []string{
		"script-src 'self'",
		"style-src 'self'",
		"object-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'none'",
		"form-action 'self'",
		"require-trusted-types-for 'script'",
	}
	cases := []struct {
		name         string
		method       string
		target       string
		headers      map[string]string
		wantStatus   int
		wantCache    string
		checkLanding bool
	}{
		{
			name:         "landing page",
			method:       http.MethodGet,
			target:       "/",
			wantCache:    "no-cache",
			checkLanding: true,
		},
		{
			name:      "settings page",
			method:    http.MethodGet,
			target:    "/settings",
			wantCache: "no-store",
		},
		{
			name:      "not found page",
			method:    http.MethodGet,
			target:    "/missing",
			wantCache: "no-store",
		},
		{
			name:      "api settings",
			method:    http.MethodGet,
			target:    "/api/v1/settings",
			wantCache: "no-store",
		},
		{
			name:       "static theme bootstrap asset",
			method:     http.MethodGet,
			target:     "/static/js/theme-init.js",
			wantStatus: http.StatusOK,
		},
		{
			name:       "cross-origin rejection",
			method:     http.MethodPost,
			target:     testutil.LocalBaseURL + "/api/v1/logout",
			headers:    map[string]string{"Sec-Fetch-Site": "cross-site"},
			wantStatus: http.StatusForbidden,
			wantCache:  "no-store",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, nil)
			for key, value := range tc.headers {
				req.Header.Set(key, value)
			}
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)

			if tc.wantStatus != 0 {
				assert.Equal(t, tc.wantStatus, res.Code)
			}

			policy := res.Header().Get("Content-Security-Policy")
			for _, directive := range directives {
				assert.Contains(t, policy, directive)
			}
			assert.NotContains(t, policy, "unsafe-inline")
			assert.NotContains(t, policy, "unsafe-eval")

			assert.Equal(t, "nosniff", res.Header().Get("X-Content-Type-Options"))
			assert.Equal(t, "DENY", res.Header().Get("X-Frame-Options"))
			assert.Equal(t, "no-referrer", res.Header().Get("Referrer-Policy"))
			assert.Equal(t, "same-origin-allow-popups", res.Header().Get("Cross-Origin-Opener-Policy"))
			assert.Equal(t, "same-origin", res.Header().Get("Cross-Origin-Resource-Policy"))
			assert.Equal(t, "camera=(), geolocation=(), microphone=()", res.Header().Get("Permissions-Policy"))

			if tc.wantCache != "" {
				assert.Equal(t, tc.wantCache, res.Header().Get("Cache-Control"))
			}

			if tc.checkLanding {
				body := res.Body.String()
				assert.NotContains(t, body, "<script>")
				assert.Contains(t, body, `src="/static/js/theme-init.js?v=`)
				themeInitIndex := strings.Index(body, "/static/js/theme-init.js")
				appCSSIndex := strings.Index(body, "/static/css/app.css")
				assert.NotEqual(t, -1, themeInitIndex)
				assert.NotEqual(t, -1, appCSSIndex)
				assert.Less(t, themeInitIndex, appCSSIndex)
			}
		})
	}
}

func TestHSTSFollowsConfiguredOrigin(t *testing.T) {
	for _, tc := range []struct {
		name           string
		baseURL        string
		forwardedProto string
		want           string
	}{
		{name: "https behind proxy", baseURL: "https://journal.example", forwardedProto: "http", want: "max-age=31536000"},
		{name: "localhost ignores forwarded https", baseURL: testutil.LocalBaseURL, forwardedProto: "https"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{BaseURL: tc.baseURL, SessionKey: "test-key"}
			router := newTestRouter(cfg, provider.NewRegistry(), testutil.StubClock{Time: time.Now()}, nil)
			for _, path := range []string{"/", "/missing", "/api/v1/settings", "/static/js/theme-init.js"} {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("X-Forwarded-Proto", tc.forwardedProto)
				res := httptest.NewRecorder()
				router.ServeHTTP(res, req)
				if got := res.Header().Get("Strict-Transport-Security"); got != tc.want {
					t.Errorf("%s HSTS = %q, want %q", path, got, tc.want)
				}
			}
		})
	}
}
