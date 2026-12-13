package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/html"

	"myjournal-app/internal/config"
	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/driven/clock"
	localProvider "myjournal-app/internal/driven/provider/local"
	"myjournal-app/internal/testutil"
)

func TestAssetHashDeterministicAndRendered(t *testing.T) {
	first, err := NewRenderer()
	require.NoError(t, err)
	second, err := NewRenderer()
	require.NoError(t, err)

	assert.Regexp(t, `^[0-9a-f]{12}$`, first.assetVersion)
	assert.Equal(t, first.assetVersion, second.assetVersion)
	assert.Equal(t, first.assetVersion, first.languages["id"].assetVersion)

	for _, tc := range []struct {
		locale   string
		skipText string
	}{
		{locale: "en", skipText: "Skip to main content"},
		{locale: "id", skipText: "Lewati ke konten utama"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			first.languages[tc.locale].renderPage(recorder, pageData{Page: "calendar", SignedIn: true, AppScripts: true})
			require.Equal(t, http.StatusOK, recorder.Code)
			body := recorder.Body.String()

			assert.Contains(t, body, `<meta name="color-scheme" content="light dark">`)
			assert.Contains(t, body, `<a class="mj-skip-link" href="#main-content">`+tc.skipText+`</a>`)
			assert.Contains(t, body, `<main id="main-content" class="mj-main">`)
			assert.Contains(t, body, `href="/static/css/app.css?v=`+first.assetVersion+`"`)
			assert.Contains(t, body, `src="/static/js/timezone.js?v=`+first.assetVersion+`"`)
			assert.Contains(t, body, `src="/static/js/theme-init.js?v=`+first.assetVersion+`"`)
			assert.Contains(t, body, `<script src="/static/js/theme.js?v=`+first.assetVersion+`" defer></script>`)
			assert.Contains(t, body, `<script src="/static/js/language.js?v=`+first.assetVersion+`" defer></script>`)
			assert.Contains(t, body, `<script src="/static/js/calendar-picker.js?v=`+first.assetVersion+`" defer></script>`)
			assert.Contains(t, body, `<script src="/static/js/draft-cleanup.js?v=`+first.assetVersion+`" defer></script>`)
			assert.Contains(t, body, `<script src="/static/js/app.js?v=`+first.assetVersion+`" defer></script>`)
		})
	}
}

func TestStaticAssetCacheControl(t *testing.T) {
	renderer := testRenderer(t)
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "0123456789abcdef0123456789abcdef"}
	router := newTestRouter(cfg, provider.NewRegistry(), clock.System{}, nil)

	tests := []struct {
		name      string
		target    string
		wantCache string
	}{
		{
			name:      "matching version css is immutable",
			target:    "/static/css/app.css?v=" + renderer.assetVersion,
			wantCache: "public, max-age=31536000, immutable",
		},
		{
			name:      "matching version js is immutable",
			target:    "/static/js/theme.js?v=" + renderer.assetVersion,
			wantCache: "public, max-age=31536000, immutable",
		},
		{
			name:      "unversioned asset uses no-cache",
			target:    "/static/css/app.css",
			wantCache: "public, no-cache",
		},
		{
			name:      "mismatched version uses no-cache",
			target:    "/static/js/app.js?v=stale",
			wantCache: "public, no-cache",
		},
		{
			name:      "duplicate version parameter uses no-cache",
			target:    "/static/js/app.js?v=" + renderer.assetVersion + "&v=other",
			wantCache: "public, no-cache",
		},
		{
			name:      "manifest uses no-cache",
			target:    "/static/manifest.webmanifest",
			wantCache: "public, no-cache",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, tt.target, nil))
			require.Equal(t, http.StatusOK, recorder.Code)
			assert.Equal(t, tt.wantCache, recorder.Header().Get("Cache-Control"))
		})
	}
}

func TestPublicVsSessionPageCacheControl(t *testing.T) {
	cfg := config.Config{BaseURL: testutil.LocalBaseURL, SessionKey: "0123456789abcdef0123456789abcdef"}
	router := newTestRouter(cfg, provider.NewRegistry(localProvider.New(cfg.BaseURL, "")), clock.System{}, nil)

	publicPaths := []string{
		"/", "/help", "/privacy", "/terms",
		"/en/", "/en/help", "/en/privacy", "/en/terms",
		"/id/", "/id/help", "/id/privacy", "/id/terms",
	}
	for _, path := range publicPaths {
		t.Run("unauthenticated "+path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			require.Equal(t, http.StatusOK, recorder.Code)
			assert.Equal(t, "no-cache", recorder.Header().Get("Cache-Control"))
		})
		t.Run("authenticated "+path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			addLocalSessionCookie(t, req, cfg.SessionKey)
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			require.Equal(t, http.StatusOK, recorder.Code)
			assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
		})
	}

	for _, path := range []string{"/entries", "/calendar", "/settings", "/sign-in", "/sign-in-failed", "/api/v1/entries", "/api/v1/settings"} {
		t.Run("session or api "+path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			addLocalSessionCookie(t, req, cfg.SessionKey)
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
		})
	}
}

func TestLandingSummaryContainsNoHeading(t *testing.T) {
	renderer := testRenderer(t)
	recorder := httptest.NewRecorder()
	renderer.renderPublicPage(recorder, testutil.LocalBaseURL, pageData{Page: "landing"})
	require.Equal(t, http.StatusOK, recorder.Code)

	doc, err := html.Parse(strings.NewReader(recorder.Body.String()))
	require.NoError(t, err)

	var summaries int
	var visit func(*html.Node, bool)
	visit = func(node *html.Node, inSummary bool) {
		if node.Type == html.ElementNode && node.Data == "summary" {
			summaries++
			inSummary = true
		}
		if inSummary && node.Type == html.ElementNode {
			switch node.Data {
			case "h1", "h2", "h3", "h4", "h5", "h6":
				t.Fatalf("unexpected heading <%s> inside <summary>", node.Data)
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child, inSummary)
		}
	}
	visit(doc, false)
	assert.Positive(t, summaries)
}
