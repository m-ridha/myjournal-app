package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"myjournal-app/internal/config"
	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driven/provider/local"
	"myjournal-app/internal/driver/web/api"
	"myjournal-app/internal/driver/web/handler"
	"myjournal-app/internal/testutil"
)

func TestAPIRouterErrorEnvelopes(t *testing.T) {
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "test-key"}
	registry := provider.NewRegistry(local.New(cfg.BaseURL, t.TempDir()))
	router := newTestRouter(cfg, registry, testutil.StubClock{Time: now}, nil)
	for _, tc := range []struct {
		method, path, site string
		status             int
		code               api.ErrorCode
		desc               string
	}{
		{"GET", "/api/v1/entries/invalid", "", 400, api.ErrorCodeInvalidRequest, "Invalid request."},
		{"GET", "/api/v1/entries?page=no", "", 400, api.ErrorCodeInvalidRequest, "Invalid request."},
		{"GET", "/api/v1/calendar", "", 400, api.ErrorCodeInvalidRequest, "Invalid request."},
		{"GET", "/api/v1/settings", "", 401, api.ErrorCodeUnauthorized, "Sign in to continue."},
		{"GET", "/api/v1/unknown", "", 404, api.ErrorCodeNotFound, "Not found."},
		{"PATCH", "/api/v1/entries/2026-10-09", "", 405, api.ErrorCodeMethodNotAllowed, "Method not allowed."},
		{"PUT", "/api/v1/entries/2026-10-09", "cross-site", 403, api.ErrorCodeCrossOriginForbidden, "This request was blocked. Open the app directly and try again."},
		{"GET", "/api/v1/auth/google/login", "", 404, api.ErrorCodeProviderUnavailable, "The requested sign-in provider is unavailable."},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Header.Set("Sec-Fetch-Site", tc.site)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			body := checkAPIError(t, w, tc.status, tc.code)
			if body.ErrorDescription != tc.desc {
				t.Fatalf("error_description = %q, want %q", body.ErrorDescription, tc.desc)
			}
		})
	}
}

func TestAPIRouterWrappedProviderFailures(t *testing.T) {
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "test-key"}
	for _, tc := range []struct {
		err    error
		status int
		code   api.ErrorCode
	}{
		{journal.ErrAuthRequired, 401, api.ErrorCodeUnauthorized},
		{journal.ErrUnavailable, 503, api.ErrorCodeTemporarilyUnavailable},
		{fmt.Errorf("private adapter failure"), 500, api.ErrorCodeInternalError},
	} {
		factory := func(context.Context, provider.Session) (handler.JournalService, error) {
			return nil, fmt.Errorf("sensitive context: %w", tc.err)
		}
		router := newTestRouter(cfg, provider.NewRegistry(local.New(cfg.BaseURL, t.TempDir())), testutil.StubClock{Time: now}, factory)
		for _, route := range []struct{ method, path string }{{"GET", "/api/v1/entries"}, {"GET", "/api/v1/entries/2026-10-09"}, {"PUT", "/api/v1/entries/2026-10-09"}, {"DELETE", "/api/v1/entries/2026-10-09"}, {"GET", "/api/v1/calendar?month=2026-10"}} {
			r := httptest.NewRequest(route.method, route.path, strings.NewReader(`{"text":"","base_version":""}`))
			addLocalSessionCookie(t, r, cfg.SessionKey, now)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			checkAPIError(t, w, tc.status, tc.code)
			if strings.Contains(w.Body.String(), "sensitive") || strings.Contains(w.Body.String(), "private") {
				t.Fatal("adapter details exposed")
			}
		}
	}
}

func checkAPIError(t *testing.T, w *httptest.ResponseRecorder, status int, code api.ErrorCode) api.Error {
	t.Helper()
	if w.Code != status || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status=%d type=%q body=%s", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	var body api.Error
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error != code || !body.Error.Valid() || body.ErrorDescription == "" {
		t.Fatalf("invalid error envelope: %s", w.Body.String())
	}
	return body
}

func TestMethodNotAllowedPreservesAllowedMethods(t *testing.T) {
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "test-key"}
	router := newTestRouter(cfg, provider.NewRegistry(local.New(cfg.BaseURL, t.TempDir())), testutil.StubClock{Time: time.Now()}, nil)
	for _, tc := range []struct {
		method, path string
		allowed      []string
		api          bool
	}{
		{"PATCH", "/api/v1/entries/2026-10-09", []string{"DELETE", "GET", "PUT"}, true},
		{"POST", "/api/v1/entries", []string{"GET"}, true},
		{"GET", "/api/v1/logout", []string{"POST"}, true},
		{"GET", "/settings/language", []string{"POST"}, true},
		{"POST", "/settings", []string{"GET"}, false},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if tc.api {
				checkAPIError(t, w, 405, api.ErrorCodeMethodNotAllowed)
			} else if w.Code != 405 {
				t.Fatalf("status=%d", w.Code)
			}
			var allowed []string
			for _, value := range w.Header().Values("Allow") {
				for _, method := range strings.Split(value, ",") {
					if method = strings.TrimSpace(method); method != "" {
						allowed = append(allowed, method)
					}
				}
			}
			sort.Strings(allowed)
			if !slices.Equal(allowed, tc.allowed) {
				t.Fatalf("Allow=%v want=%v", allowed, tc.allowed)
			}
		})
	}
}
