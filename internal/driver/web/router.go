package web

import (
	"io/fs"
	"net/http"
	"strings"
	"time"

	"cloud.google.com/go/civil"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"myjournal-app/assets"
	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driver/web/api"
	"myjournal-app/internal/driver/web/authsession"
	"myjournal-app/internal/driver/web/handler"
	"myjournal-app/internal/driver/web/i18n"
	webMiddleware "myjournal-app/internal/driver/web/middleware"
)

const (
	apiPathPrefix       = "/api/v1/"
	webRequestTimeout   = 30 * time.Second
	manifestContentType = "application/manifest+json"
)

func NewRouter(cfg Options, registry provider.Catalog, clk journal.Clock, serviceFactory handler.ServiceFactory, renderer *Renderer, connections handler.ConnectionService) http.Handler {

	// Build immutable language-specific handlers once; requests never mutate a
	// shared renderer or API handler's catalog.
	handlers := make(map[string]http.Handler, len(renderer.languages))
	for locale, localized := range renderer.languages {
		handlers[locale] = newLocaleRouter(cfg, registry, clk, serviceFactory, localized, connections)
	}
	fallback := handlers["en"]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selected := fallback
		if cookie, err := r.Cookie(languageCookieName); err == nil {
			if localized, ok := handlers[cookie.Value]; ok {
				selected = localized
			}
		}
		if locale, _, ok := publicRoute(r.URL.Path); ok {
			selected = handlers[locale]
			// Following an explicit language link also preserves that choice in the app.
			if cookie, err := r.Cookie(languageCookieName); r.Method == http.MethodGet && (err != nil || cookie.Value != locale) {
				setLanguageCookie(w, locale, cfg.HTTPS)
			}
		}
		selected.ServeHTTP(w, r)
	})
}

func newLocaleRouter(cfg Options, registry provider.Catalog, clk journal.Clock, serviceFactory handler.ServiceFactory, renderer *Renderer, connections handler.ConnectionService) http.Handler {

	r := chi.NewRouter()
	r.Use(webMiddleware.SecurityHeaders)
	r.Use(searchIndexing)
	// Trust startup configuration rather than client-supplied proxy headers.
	if cfg.HTTPS {
		r.Use(webMiddleware.StrictTransportSecurity)
	}
	r.Use(middleware.RequestID)
	r.Use(webMiddleware.RequestLog)
	r.Use(webMiddleware.Recoverer(func(w http.ResponseWriter, r *http.Request) {
		if isJSONErrorPath(r.URL.Path) {
			api.WriteError(w, http.StatusInternalServerError, api.ErrorCodeInternalError, renderer.catalog.Text(i18n.KeyErrorInternal))
			return
		}
		http.Error(w, renderer.catalog.Text(i18n.KeyErrorInternal), http.StatusInternalServerError)
	}))
	r.Use(middleware.Timeout(webRequestTimeout))
	r.Use(webMiddleware.TimeZone)
	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.WriteError(w, http.StatusForbidden, api.ErrorCodeCrossOriginForbidden, renderer.catalog.Text(i18n.KeyErrorCrossOrigin))
	}))
	r.Use(protection.Handler)
	r.Use(canonicalGoogleLogin(cfg.BaseURL))

	if staticFS, err := fs.Sub(assets.FS, "static"); err == nil {
		staticHandler := http.StripPrefix("/static/", http.FileServer(http.FS(staticFS)))
		r.HandleFunc("/static/manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
			// Do not rely on the host OS MIME database for this extension.
			w.Header().Set("Content-Type", manifestContentType)
			staticHandler.ServeHTTP(w, r)
		})
		r.Handle("/static/*", staticHandler)
	}

	registerAPIRoutes(r, cfg, registry, clk, serviceFactory, renderer, connections)
	registerWebRoutes(r, cfg, registry, clk, renderer, connections)

	r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
		// Match against the registered routes, using separate contexts so probing
		// methods cannot modify the rejected request's routing parameters.
		for _, method := range []string{http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace} {
			if r.Match(chi.NewRouteContext(), method, req.URL.Path) {
				w.Header().Add("Allow", method)
			}
		}

		if isJSONErrorPath(req.URL.Path) {
			api.WriteError(w, http.StatusMethodNotAllowed, api.ErrorCodeMethodNotAllowed, renderer.catalog.Text(i18n.KeyErrorMethodNotAllowed))
			return
		}
		http.Error(w, renderer.catalog.Text(i18n.KeyErrorMethodNotAllowed), http.StatusMethodNotAllowed)
	})
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, apiPathPrefix) {
			api.WriteError(w, http.StatusNotFound, api.ErrorCodeNotFound, renderer.catalog.Text(i18n.KeyErrorNotFound))
			return
		}
		_, err := currentSession(r, cfg.Session.Codec, registry, clk.Now())
		renderer.renderNotFoundPage(w, err == nil)
	})

	return r
}

func registerAPIRoutes(r chi.Router, cfg Options, registry provider.Catalog, clk journal.Clock, serviceFactory handler.ServiceFactory, renderer *Renderer, connections handler.ConnectionService) {
	sessionCfg := cfg.Session
	mcpCodec := cfg.MCPAuthorizeCodec
	if mcpCodec == nil {
		mcpCodec = sessionCfg.MCPAuthorizeCodec
	}
	if sessionCfg.MCPAuthorizeCodec == nil {
		sessionCfg.MCPAuthorizeCodec = mcpCodec
	}
	apiHandler := handler.New(sessionCfg, registry, serviceFactory, renderer.catalog, clk, connections)
	api.HandlerWithOptions(apiHandler, api.ChiServerOptions{
		BaseRouter: r,
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, _ error) {
			api.WriteError(w, http.StatusBadRequest, api.ErrorCodeInvalidRequest, renderer.catalog.Text(i18n.KeyErrorInvalidRequest))
		},
	})

	registerDiscoveryRoutes(r, cfg.BaseURL)
	registerLanguageRoute(r, cfg, renderer)
	registerMCPAuthorizeRoutes(r, cfg, mcpCodec, registry, clk, renderer)
}

func registerWebRoutes(r chi.Router, cfg Options, registry provider.Catalog, clk journal.Clock, renderer *Renderer, connections handler.ConnectionService) {
	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		if current, err := currentSession(r, cfg.Session.Codec, registry, clk.Now()); err == nil {
			renderer.renderEntryPage(w, clk.Now().In(journal.TimeZone(r.Context())), clk, current, journal.TimeZone(r.Context()))
			return
		}
		_, googleLogin := registry.Lookup(provider.GoogleID)
		_, localLogin := registry.Lookup(provider.LocalID)
		renderer.renderPublicPage(w, cfg.BaseURL, pageData{TitleKey: "landing.title", DescriptionKey: "landing.description", SignedIn: false, Page: "landing", GoogleLogin: googleLogin, LocalLogin: localLogin})
	})
	r.Get("/sign-in", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex")
		_, googleLogin := registry.Lookup(provider.GoogleID)
		_, localLogin := registry.Lookup(provider.LocalID)
		renderer.renderPage(w, pageData{TitleKey: "auth.title", Page: "signin", GoogleLogin: googleLogin, LocalLogin: localLogin})
	})
	r.Get("/sign-in-failed", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Robots-Tag", "noindex")
		_, err := currentSession(r, cfg.Session.Codec, registry, clk.Now())
		renderer.renderPage(w, pageData{TitleKey: "signInFailed.title", Page: "signinfailed", SignedIn: err == nil})
	})
	r.Get("/entries/today", func(w http.ResponseWriter, r *http.Request) {
		current, err := currentSession(r, cfg.Session.Codec, registry, clk.Now())
		if err != nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		renderer.renderEntryPage(w, clk.Now().In(journal.TimeZone(r.Context())), clk, current, journal.TimeZone(r.Context()))
	})
	r.Get("/entries/{date}", func(w http.ResponseWriter, r *http.Request) {
		current, err := currentSession(r, cfg.Session.Codec, registry, clk.Now())
		if err != nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		dateStr := chi.URLParam(r, "date")
		date, err := time.Parse(time.DateOnly, dateStr)
		if err != nil {
			renderer.renderNotFoundPage(w, true)
			return
		}
		if journal.ValidateEntryDate(civil.DateOf(date), civil.DateOf(clk.Now().In(journal.TimeZone(r.Context())))) != nil {
			renderer.renderNotFoundPage(w, true)
			return
		}
		renderer.renderEntryPage(w, date, clk, current, journal.TimeZone(r.Context()))
	})
	r.Get("/entries", func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r, cfg.Session.Codec, registry, clk.Now()) {
			return
		}
		renderer.renderPage(w, pageData{TitleKey: "entries.title", SignedIn: true, Page: "entries"})
	})
	r.Get("/calendar", func(w http.ResponseWriter, r *http.Request) {
		if !requireSession(w, r, cfg.Session.Codec, registry, clk.Now()) {
			return
		}
		renderer.renderPage(w, pageData{TitleKey: "calendar.title", SignedIn: true, Page: "calendar", Today: civil.DateOf(clk.Now().In(journal.TimeZone(r.Context()))).String()})
	})
	r.Get("/settings", func(w http.ResponseWriter, r *http.Request) {
		current, err := currentSession(r, cfg.Session.Codec, registry, clk.Now())
		if err != nil {
			renderer.renderPage(w, pageData{TitleKey: "settings.title", Page: "settings"})
			return
		}
		settings, folderErr := connections.Settings(r.Context(), current)
		folderURL := settings.FolderURL
		renderer.renderPage(w, pageData{TitleKey: "settings.title", SignedIn: true, Page: "settings", AccountName: current.AccountEmail, DraftScope: authsession.DraftScope(current), FolderName: renderer.catalog.Text("app.name"), FolderURL: folderURL, FolderUnavailable: folderErr != nil})
	})
	r.Get("/privacy", func(w http.ResponseWriter, r *http.Request) {
		_, err := currentSession(r, cfg.Session.Codec, registry, clk.Now())
		renderer.renderPublicPage(w, cfg.BaseURL, pageData{TitleKey: "privacy.title", DescriptionKey: "privacy.description", SignedIn: err == nil, Page: "privacy"})
	})
	r.Get("/terms", func(w http.ResponseWriter, r *http.Request) {
		_, err := currentSession(r, cfg.Session.Codec, registry, clk.Now())
		renderer.renderPublicPage(w, cfg.BaseURL, pageData{TitleKey: "terms.title", DescriptionKey: "terms.description", SignedIn: err == nil, Page: "terms"})
	})
	r.Get("/help", func(w http.ResponseWriter, r *http.Request) {
		_, err := currentSession(r, cfg.Session.Codec, registry, clk.Now())
		renderer.renderPublicPage(w, cfg.BaseURL, pageData{TitleKey: "help.title", DescriptionKey: "help.description", SignedIn: err == nil, Page: "help"})
	})
	for _, page := range publicPages {
		r.Get(localizedPublicPath(renderer.catalog.Locale(), page.path), func(w http.ResponseWriter, r *http.Request) {
			_, err := currentSession(r, cfg.Session.Codec, registry, clk.Now())
			_, googleLogin := registry.Lookup(provider.GoogleID)
			_, localLogin := registry.Lookup(provider.LocalID)
			renderer.renderPublicPage(w, cfg.BaseURL, pageData{Page: page.page, SignedIn: err == nil, GoogleLogin: googleLogin, LocalLogin: localLogin})
		})
	}
}

func isJSONErrorPath(path string) bool {
	return strings.HasPrefix(path, apiPathPrefix) || path == languageRoutePath
}

func (renderer *Renderer) renderNotFoundPage(w http.ResponseWriter, signedIn bool) {
	// The 404 page renders session-dependent navigation, so it must not be cached.
	w.Header().Set("Cache-Control", "no-store")
	renderer.renderPageStatus(w, http.StatusNotFound, pageData{TitleKey: "notFound.title", DescriptionKey: "notFound.description", Page: "notfound", SignedIn: signedIn})
}

func (renderer *Renderer) renderEntryPage(w http.ResponseWriter, date time.Time, clk journal.Clock, current provider.Session, location *time.Location) {
	today := clk.Now().In(location)
	renderer.renderPage(w, pageData{
		Title:          renderer.catalog.FormatDate(date),
		DraftScope:     authsession.DraftScope(current),
		DescriptionKey: "editor.description",
		SignedIn:       true,
		Page:           "editor",
		Date:           date.Format(time.DateOnly),
		Today:          civil.DateOf(today).String(),
		IsToday:        date.Year() == today.Year() && date.Month() == today.Month() && date.Day() == today.Day(),
	})
}

func currentSession(r *http.Request, codec authsession.Codec, registry provider.Catalog, now time.Time) (provider.Session, error) {
	return authsession.Read(r, codec, registry, now)
}

func requireSession(w http.ResponseWriter, r *http.Request, codec authsession.Codec, registry provider.Catalog, now time.Time) bool {
	if _, err := currentSession(r, codec, registry, now); err == nil {
		return true
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return false
}

// Scope browser drafts by provider/account without exposing account labels or credentials.
